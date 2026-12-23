package a2a_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/YasserCR/galdor/pkg/a2a"
)

// roundTripFunc serves HTTP requests from a function, with no network.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// fakeResponse builds a response with the given status, content type
// and body.
func fakeResponse(status int, contentType string, body io.Reader) *http.Response {
	h := http.Header{}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(body)}
}

// recordedCall is one JSON-RPC request a scriptedAgent received.
type recordedCall struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// scriptedAgent is a JSON-RPC endpoint that records every request and
// answers each with the same raw body.
type scriptedAgent struct {
	mu    sync.Mutex
	calls []recordedCall
	reply string
	ctype string
}

func (a *scriptedAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var c recordedCall
	_ = json.NewDecoder(r.Body).Decode(&c)
	a.mu.Lock()
	a.calls = append(a.calls, c)
	reply, ctype := a.reply, a.ctype
	a.mu.Unlock()
	if ctype == "" {
		ctype = "application/json"
	}
	w.Header().Set("Content-Type", ctype)
	_, _ = io.WriteString(w, reply)
}

func (a *scriptedAgent) last(t *testing.T) recordedCall {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.calls) == 0 {
		t.Fatal("the agent received no request")
	}
	return a.calls[len(a.calls)-1]
}

func (a *scriptedAgent) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.calls)
}

// startScripted serves a scriptedAgent answering reply and returns it
// with its URL.
func startScripted(t *testing.T, reply string) (*scriptedAgent, string) {
	t.Helper()
	a := &scriptedAgent{reply: reply}
	ts := httptest.NewServer(a)
	t.Cleanup(ts.Close)
	return a, ts.URL
}

func params(t *testing.T, c recordedCall) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(c.Params, &p); err != nil {
		t.Fatalf("params %s: %v", c.Params, err)
	}
	return p
}

func wantErrContains(t *testing.T, err error, sub string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("err = %v, want one containing %q", err, sub)
	}
}

// firstStreamErr drains a stream and returns its first error, failing
// when the stream yields none.
func firstStreamErr(t *testing.T, seq func(func(a2a.StreamResponse, error) bool)) error {
	t.Helper()
	for _, err := range seq {
		if err != nil {
			return err
		}
	}
	t.Fatal("the stream ended without an error")
	return nil
}

func TestClient_LocalValidation(t *testing.T) {
	t.Parallel()
	agent, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	c := a2a.NewClient(url)
	ctx := ctx5(t)
	empty := a2a.Message{Role: a2a.RoleUser}

	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"SendMessage without parts", func() error {
			_, err := c.SendMessage(ctx, a2a.SendMessageRequest{Message: empty})
			return err
		}, "message has no parts"},
		{"SendTask without parts", func() error {
			_, err := c.SendTask(ctx, empty)
			return err
		}, "SendTask: message has no parts"},
		{"GetTask without id", func() error {
			_, err := c.GetTask(ctx, "", 0)
			return err
		}, "GetTask: id is required"},
		{"CancelTask without id", func() error {
			_, err := c.CancelTask(ctx, "")
			return err
		}, "CancelTask: id is required"},
		{"SendStreamingMessage without parts", func() error {
			return firstStreamErr(t, c.SendStreamingMessage(ctx, a2a.SendMessageRequest{Message: empty}))
		}, "message has no parts"},
		{"SubscribeToTask without id", func() error {
			return firstStreamErr(t, c.SubscribeToTask(ctx, ""))
		}, "SubscribeToTask: id is required"},
	}
	for _, tc := range cases {
		wantErrContains(t, tc.call(), tc.want)
	}
	if n := agent.count(); n != 0 {
		t.Errorf("invalid calls reached the agent %d times", n)
	}
}

func TestClient_SendMessageFillsDefaults(t *testing.T) {
	t.Parallel()
	agent, url := startScripted(t,
		`{"jsonrpc":"2.0","id":1,"result":{"message":{"messageId":"r","role":"ROLE_AGENT","parts":[{"text":"hi"}]}}}`)
	c := a2a.NewClient(url, a2a.WithTenant("acme"))

	resp, err := c.SendMessage(ctx5(t), a2a.SendMessageRequest{Message: a2a.Message{Parts: []a2a.Part{a2a.TextPart("x")}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message == nil || resp.Message.Text() != "hi" || resp.Task != nil {
		t.Errorf("response = %+v", resp)
	}
	p := params(t, agent.last(t))
	msg := p["message"].(map[string]any)
	if msg["role"] != string(a2a.RoleUser) || msg["messageId"] == "" || msg["messageId"] == nil {
		t.Errorf("message defaults not filled: %v", msg)
	}
	if p["tenant"] != "acme" {
		t.Errorf("tenant = %v, want acme", p["tenant"])
	}

	// A direct message is not a task.
	_, err = c.SendTask(ctx5(t), a2a.UserText("x"))
	wantErrContains(t, err, "answered with a message, not a task")
}

func TestClient_SendMessageRejectsAmbiguousResponse(t *testing.T) {
	t.Parallel()
	for _, result := range []string{
		`{}`,
		`{"task":{"id":"t","status":{"state":"TASK_STATE_COMPLETED"}},"message":{"messageId":"m","role":"ROLE_AGENT","parts":[{"text":"x"}]}}`,
	} {
		_, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":`+result+`}`)
		_, err := a2a.NewClient(url).SendMessage(ctx5(t), a2a.SendMessageRequest{Message: a2a.UserText("x")})
		wantErrContains(t, err, "exactly one of task or message")
	}
}

func TestClient_GetTaskNegativeHistorySendsZero(t *testing.T) {
	t.Parallel()
	agent, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":{"id":"t","contextId":"c","status":{"state":"TASK_STATE_COMPLETED"}}}`)
	task, err := a2a.NewClient(url).GetTask(ctx5(t), "t", -1)
	if err != nil {
		t.Fatal(err)
	}
	if task.SessionID != "c" {
		t.Errorf("SessionID = %q, want the context id", task.SessionID)
	}
	p := params(t, agent.last(t))
	if h, ok := p["historyLength"].(float64); !ok || h != 0 {
		t.Errorf("historyLength = %v, want 0", p["historyLength"])
	}
}

func TestClient_ListTasksSendsUTCTimestamp(t *testing.T) {
	t.Parallel()
	agent, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":{"tasks":[{"id":"t","contextId":"c","status":{"state":"TASK_STATE_COMPLETED"}}],"nextPageToken":"","pageSize":50,"totalSize":1}}`)
	after := time.Date(2026, 3, 1, 12, 0, 0, 0, time.FixedZone("UTC+5", 5*3600))
	resp, err := a2a.NewClient(url).ListTasks(ctx5(t), a2a.ListTasksRequest{StatusTimestampAfter: &after})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].SessionID != "c" {
		t.Errorf("tasks = %+v", resp.Tasks)
	}
	if got := params(t, agent.last(t))["statusTimestampAfter"]; got != "2026-03-01T07:00:00Z" {
		t.Errorf("statusTimestampAfter = %v, want 2026-03-01T07:00:00Z", got)
	}
}

func TestClient_PushNotificationConfigs(t *testing.T) {
	t.Parallel()
	ctx := ctx5(t)

	// Against an agent that supports them, results decode and the
	// client's tenant is sent.
	cfg := `{"tenant":"acme","id":"cfg-1","taskId":"t","url":"https://hook.example"}`
	agent, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":`+cfg+`}`)
	c := a2a.NewClient(url, a2a.WithTenant("acme"))

	created, err := c.CreateTaskPushNotificationConfig(ctx, a2a.TaskPushNotificationConfig{TaskID: "t", URL: "https://hook.example"})
	if err != nil || created.ID != "cfg-1" || created.URL != "https://hook.example" {
		t.Fatalf("create = %+v, %v", created, err)
	}
	if c := agent.last(t); c.Method != a2a.MethodCreatePushConfig || params(t, c)["tenant"] != "acme" {
		t.Errorf("create request = %s %s", c.Method, c.Params)
	}

	got, err := c.GetTaskPushNotificationConfig(ctx, "t", "cfg-1")
	if err != nil || got.ID != "cfg-1" || got.TaskID != "t" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	p := params(t, agent.last(t))
	if agent.last(t).Method != a2a.MethodGetPushConfig || p["taskId"] != "t" || p["id"] != "cfg-1" || p["tenant"] != "acme" {
		t.Errorf("get request = %v", p)
	}

	agent.mu.Lock()
	agent.reply = `{"jsonrpc":"2.0","id":1,"result":{"configs":[` + cfg + `],"nextPageToken":"n"}}`
	agent.mu.Unlock()
	list, err := c.ListTaskPushNotificationConfigs(ctx, a2a.ListTaskPushNotificationConfigsRequest{TaskID: "t"})
	if err != nil || len(list.Configs) != 1 || list.NextPageToken != "n" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if c := agent.last(t); c.Method != a2a.MethodListPushConfigs || params(t, c)["tenant"] != "acme" {
		t.Errorf("list request = %s %s", c.Method, c.Params)
	}

	// Delete succeeds on a result-less reply.
	agent.mu.Lock()
	agent.reply = `{"jsonrpc":"2.0","id":1}`
	agent.mu.Unlock()
	if err = c.DeleteTaskPushNotificationConfig(ctx, "t", "cfg-1"); err != nil {
		t.Fatal(err)
	}
	if c := agent.last(t); c.Method != a2a.MethodDeletePushConfig || params(t, c)["id"] != "cfg-1" {
		t.Errorf("delete request = %s %s", c.Method, c.Params)
	}

	// The Server does not send push notifications.
	_, real, _ := startV1(t, nil, nil)
	_, err = real.GetTaskPushNotificationConfig(ctx, "t", "x")
	wantCode(t, err, a2a.ErrCodePushNotificationNotSupported, "PUSH_NOTIFICATION_NOT_SUPPORTED")
	_, err = real.ListTaskPushNotificationConfigs(ctx, a2a.ListTaskPushNotificationConfigsRequest{TaskID: "t"})
	wantCode(t, err, a2a.ErrCodePushNotificationNotSupported, "")
	err = real.DeleteTaskPushNotificationConfig(ctx, "t", "x")
	wantCode(t, err, a2a.ErrCodePushNotificationNotSupported, "")
}

func TestClient_ExtendedCardSendsTenant(t *testing.T) {
	t.Parallel()
	agent, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":{"name":"ext"}}`)
	card, err := a2a.NewClient(url, a2a.WithTenant("acme")).GetExtendedAgentCard(ctx5(t))
	if err != nil || card.Name != "ext" {
		t.Fatalf("card = %+v, %v", card, err)
	}
	if p := params(t, agent.last(t)); p["tenant"] != "acme" {
		t.Errorf("params = %v, want the tenant", p)
	}
}

func TestClient_ResponseDecodingErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body, want string
	}{
		{"not JSON", `<html>`, "a2a: decode response"},
		{"result of the wrong shape", `{"jsonrpc":"2.0","id":1,"result":[1,2]}`, "a2a: decode GetTask result"},
		{"HTTP error", "", "a2a: HTTP 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var url string
			if tc.body == "" {
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "boom", http.StatusInternalServerError)
				}))
				t.Cleanup(ts.Close)
				url = ts.URL
			} else {
				_, url = startScripted(t, tc.body)
			}
			_, err := a2a.NewClient(url).GetTask(ctx5(t), "t", 0)
			wantErrContains(t, err, tc.want)
		})
	}
}

func TestClient_EncodeAndRequestErrors(t *testing.T) {
	t.Parallel()
	ctx := ctx5(t)

	// Metadata that cannot be encoded fails before any request.
	agent, url := startScripted(t, `{}`)
	c := a2a.NewClient(url)
	_, err := c.SendTask(ctx, a2a.UserText("x"), a2a.WithMetadata(map[string]any{"f": func() {}}))
	wantErrContains(t, err, "a2a: encode SendMessage params")
	err = firstStreamErr(t, c.SendStreamingMessage(ctx, a2a.SendMessageRequest{
		Message: a2a.UserText("x"), Metadata: map[string]any{"ch": make(chan int)},
	}))
	wantErrContains(t, err, "a2a: encode SendStreamingMessage params")
	if n := agent.count(); n != 0 {
		t.Errorf("unencodable calls reached the agent %d times", n)
	}

	// A base URL that is not a URL fails to build the request.
	bad := a2a.NewClient("http://bad host")
	if _, err := bad.GetTask(ctx, "t", 0); err == nil {
		t.Error("GetTask on an invalid URL succeeded")
	}
	if err := firstStreamErr(t, bad.SubscribeToTask(ctx, "t")); err == nil || strings.Contains(err.Error(), "HTTP transport") {
		t.Errorf("SubscribeToTask on an invalid URL: %v, want a request error", err)
	}
	bad.AgentCardURL = "http://bad host/card"
	if _, err := bad.FetchAgentCard(ctx); err == nil || strings.Contains(err.Error(), "fetch agent card") {
		t.Errorf("FetchAgentCard on an invalid URL: %v, want a request error", err)
	}
}

func TestClient_TransportErrors(t *testing.T) {
	t.Parallel()
	ctx := ctx5(t)
	errDown := errors.New("link down")
	errRead := errors.New("body read failed")

	down := a2a.NewClient("http://agent.invalid", a2a.WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errDown }),
	}))
	if _, err := down.GetTask(ctx, "t", 0); !errors.Is(err, errDown) || !strings.Contains(err.Error(), "a2a: HTTP transport") {
		t.Errorf("call: %v, want the transport error", err)
	}
	if err := firstStreamErr(t, down.SubscribeToTask(ctx, "t")); !errors.Is(err, errDown) || !strings.Contains(err.Error(), "a2a: HTTP transport") {
		t.Errorf("stream: %v, want the transport error", err)
	}

	broken := a2a.NewClient("http://agent.invalid", a2a.WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeResponse(http.StatusOK, "application/json", iotest.ErrReader(errRead)), nil
		}),
	}))
	if _, err := broken.GetTask(ctx, "t", 0); !errors.Is(err, errRead) || !strings.Contains(err.Error(), "a2a: response") {
		t.Errorf("call: %v, want the read error", err)
	}
	if _, err := broken.FetchAgentCard(ctx); !errors.Is(err, errRead) || !strings.Contains(err.Error(), "a2a: agent card") {
		t.Errorf("card: %v, want the read error", err)
	}

	// A nil http.Client keeps the default one, which reaches the server.
	_, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":{"id":"t","status":{"state":"TASK_STATE_COMPLETED"}}}`)
	if _, err := a2a.NewClient(url, a2a.WithHTTPClient(nil)).GetTask(ctx, "t", 0); err != nil {
		t.Errorf("WithHTTPClient(nil): %v", err)
	}
}

func TestClient_FetchAgentCardErrors(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/missing/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no card here", http.StatusNotFound)
	})
	mux.HandleFunc("/garbled/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "{not json")
	})
	mux.HandleFunc("/moved/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/card", http.StatusFound)
	})
	mux.HandleFunc("/card", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"name":"relocated"}`)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	ctx := ctx5(t)

	_, err := a2a.NewClient(ts.URL + "/missing").FetchAgentCard(ctx)
	wantErrContains(t, err, "a2a: agent card HTTP 404: no card here")
	_, err = a2a.NewClient(ts.URL + "/garbled").FetchAgentCard(ctx)
	wantErrContains(t, err, "a2a: decode agent card")

	// A redirect on the same host is followed.
	card, err := a2a.NewClient(ts.URL + "/moved").FetchAgentCard(ctx)
	if err != nil || card.Name != "relocated" {
		t.Errorf("same-host redirect: %+v, %v", card, err)
	}
}

// sseClient returns a client whose every request is answered with an
// event stream holding body.
func sseClient(body io.Reader) *a2a.Client {
	return a2a.NewClient("http://agent.invalid", a2a.WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return fakeResponse(http.StatusOK, "text/event-stream", body), nil
		}),
	}))
}

func TestClient_StreamFraming(t *testing.T) {
	t.Parallel()
	ctx := ctx5(t)

	// A data field split over two lines is joined with a newline, a
	// comment line is ignored, and a final event without the blank
	// line that ends it is still delivered.
	body := ": keep-alive\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\n" +
		"data: \"result\":{\"task\":{\"id\":\"t\",\"contextId\":\"c\",\"status\":{\"state\":\"TASK_STATE_WORKING\"}}}}\n" +
		"\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"statusUpdate\":{\"taskId\":\"t\",\"contextId\":\"c\",\"status\":{\"state\":\"TASK_STATE_COMPLETED\"}}}}"
	var got []string
	for ev, err := range sseClient(strings.NewReader(body)).SubscribeToTask(ctx, "t") {
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case ev.Task != nil:
			if ev.Task.SessionID != "c" {
				t.Errorf("task SessionID = %q", ev.Task.SessionID)
			}
			got = append(got, "task:"+string(ev.Task.Status.State))
		case ev.StatusUpdate != nil:
			got = append(got, "status:"+string(ev.StatusUpdate.Status.State))
		}
	}
	if want := "task:TASK_STATE_WORKING,status:TASK_STATE_COMPLETED"; strings.Join(got, ",") != want {
		t.Errorf("events = %v, want %s", got, want)
	}
}

func TestClient_StreamStopsWhenConsumerBreaks(t *testing.T) {
	t.Parallel()
	frame := "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"statusUpdate\":{\"taskId\":\"t\",\"contextId\":\"c\",\"status\":{\"state\":\"TASK_STATE_WORKING\"}}}}\n\n"
	n := 0
	for _, err := range sseClient(strings.NewReader(strings.Repeat(frame, 5))).SubscribeToTask(ctx5(t), "t") {
		if err != nil {
			t.Fatal(err)
		}
		n++
		break
	}
	if n != 1 {
		t.Errorf("events after break = %d, want 1", n)
	}
}

func TestClient_StreamErrors(t *testing.T) {
	t.Parallel()
	ctx := ctx5(t)
	errRead := errors.New("connection reset")

	// A read error mid-stream ends it with the cause.
	err := firstStreamErr(t, sseClient(io.MultiReader(strings.NewReader("data: {"), iotest.ErrReader(errRead))).SubscribeToTask(ctx, "t"))
	if !errors.Is(err, errRead) || !strings.Contains(err.Error(), "a2a: SubscribeToTask stream") {
		t.Errorf("read error: %v", err)
	}

	// An event that is not a JSON-RPC envelope ends it.
	err = firstStreamErr(t, sseClient(strings.NewReader("data: nope\n\n")).SubscribeToTask(ctx, "t"))
	wantErrContains(t, err, "a2a: decode response")

	// An error event carries the agent's error.
	err = firstStreamErr(t, sseClient(strings.NewReader(
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32001,\"message\":\"Task not found\"}}\n\n")).SubscribeToTask(ctx, "t"))
	wantCode(t, err, a2a.ErrCodeTaskNotFound, "")

	// A JSON success reply where a stream was expected is refused.
	agent, url := startScripted(t, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	err = firstStreamErr(t, a2a.NewClient(url).SubscribeToTask(ctx, "t"))
	wantErrContains(t, err, `a2a: SubscribeToTask: expected an event stream, got "application/json"`)
	if agent.count() != 1 {
		t.Errorf("requests = %d, want 1", agent.count())
	}

	// An HTTP error status ends the stream with the body.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gateway down", http.StatusBadGateway)
	}))
	t.Cleanup(ts.Close)
	err = firstStreamErr(t, a2a.NewClient(ts.URL).SubscribeToTask(ctx, "t"))
	wantErrContains(t, err, "a2a: HTTP 502: gateway down")
}
