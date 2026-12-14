package a2a_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/a2a"
)

func v1Card(url string) a2a.AgentCard {
	return a2a.AgentCard{
		Name:        "v1-agent",
		Description: "fixture",
		Version:     "2.0.0",
		SupportedInterfaces: []a2a.AgentInterface{
			{URL: url, ProtocolBinding: a2a.BindingJSONRPC, ProtocolVersion: a2a.ProtocolVersion},
		},
		Capabilities: a2a.AgentCapabilities{Streaming: true},
		Skills:       []a2a.AgentSkill{{ID: "s", Name: "S", Description: "d", Tags: []string{"t"}}},
	}
}

// startV1 serves handler behind a card built by mod, and returns the
// server's URL and a client for it.
func startV1(t *testing.T, handler a2a.Handler, mod func(*a2a.AgentCard)) (string, *a2a.Client, *a2a.Server) {
	t.Helper()
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	card := v1Card(ts.URL)
	if mod != nil {
		mod(&card)
	}
	srv := a2a.NewServer(card, handler)
	mux.Handle("/", srv)
	t.Cleanup(func() { _ = srv.Close(); ts.Close() })
	return ts.URL, a2a.NewClient(ts.URL), srv
}

func ctx5(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// rawCall posts a JSON-RPC request and returns the decoded envelope.
func rawCall(t *testing.T, url, method, params string, header map[string]string) map[string]any {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":7,"method":"` + method + `","params":` + params + `}`
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

var v1Header = map[string]string{"A2A-Version": "1.0"}

func completing(text string) a2a.Handler {
	return a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		t.AddArtifact(a2a.Artifact{Name: "answer", Parts: []a2a.Part{a2a.TextPart(text)}})
		t.SetStatus(a2a.TaskStateCompleted, nil)
		return nil
	})
}

func wantCode(t *testing.T, err error, code int, reason string) {
	t.Helper()
	var e *a2a.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v, want *a2a.Error %d", err, code)
	}
	if e.Code != code {
		t.Fatalf("code = %d (%s), want %d", e.Code, e.Message, code)
	}
	if reason != "" && e.Reason() != reason {
		t.Fatalf("reason = %q, want %q (data %s)", e.Reason(), reason, e.Data)
	}
}

func TestV1_AgentCard(t *testing.T) {
	t.Parallel()
	url, c, _ := startV1(t, nil, nil)

	card, err := c.FetchAgentCard(ctx5(t))
	if err != nil {
		t.Fatal(err)
	}
	i, ok := card.Interface(a2a.BindingJSONRPC)
	if !ok || i.URL != url || i.ProtocolVersion != "1.0" {
		t.Fatalf("interface = %+v, %v", i, ok)
	}
	if len(card.DefaultInputModes) == 0 || len(card.DefaultOutputModes) == 0 || !card.Capabilities.Streaming {
		t.Errorf("card defaults = %+v", card)
	}

	resp, err := http.Get(url + a2a.AgentCardPath)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, key := range []string{`"supportedInterfaces"`, `"protocolBinding":"JSONRPC"`, `"capabilities"`, `"skills"`, `"tags":["t"]`} {
		if !bytes.Contains(raw, []byte(key)) {
			t.Errorf("card JSON lacks %s: %s", key, raw)
		}
	}
	etag := resp.Header.Get("ETag")
	if etag == "" || !strings.Contains(resp.Header.Get("Cache-Control"), "max-age") {
		t.Errorf("card caching headers: %v", resp.Header)
	}
	req, _ := http.NewRequest(http.MethodGet, url+a2a.AgentCardPath, nil)
	req.Header.Set("If-None-Match", etag)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotModified {
		t.Errorf("conditional GET = %d, want 304", resp2.StatusCode)
	}

	// Pre-1.0 clients find the card at the old path, with its url.
	resp3, err := http.Get(url + "/.well-known/agent.json")
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	_ = json.NewDecoder(resp3.Body).Decode(&legacy)
	resp3.Body.Close()
	if legacy["url"] != url {
		t.Errorf("legacy card url = %v, want %s", legacy["url"], url)
	}
}

func TestV1_CardFromDeprecatedURL(t *testing.T) {
	t.Parallel()
	srv := a2a.NewServer(a2a.AgentCard{Name: "n", URL: "https://agent.example/rpc"}, nil)
	defer srv.Close()
	i, ok := srv.AgentCard().Interface(a2a.BindingJSONRPC)
	if !ok || i.URL != "https://agent.example/rpc" {
		t.Fatalf("derived interface = %+v, %v", i, ok)
	}
}

func TestV1_VersionHeader(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, nil, nil)
	for _, h := range []map[string]string{nil, {"A2A-Version": "0.3"}, {"A2A-Version": "2.0"}} {
		out := rawCall(t, url, "GetTask", `{"id":"x"}`, h)
		e, _ := out["error"].(map[string]any)
		if e == nil || e["code"].(float64) != a2a.ErrCodeVersionNotSupported {
			t.Fatalf("header %v: reply = %v, want -32009", h, out)
		}
		detail := e["data"].([]any)[0].(map[string]any)
		if detail["@type"] != "type.googleapis.com/google.rpc.ErrorInfo" ||
			detail["reason"] != "VERSION_NOT_SUPPORTED" || detail["domain"] != "a2a-protocol.org" {
			t.Errorf("detail = %v", detail)
		}
	}
	// A patch number is ignored, and the query parameter is accepted.
	out := rawCall(t, url, "GetTask", `{"id":"x"}`, map[string]string{"A2A-Version": "1.0.1"})
	if e := out["error"].(map[string]any); e["code"].(float64) != a2a.ErrCodeTaskNotFound {
		t.Errorf("1.0.1: %v", out)
	}
	out = rawCall(t, url+"?A2A-Version=1.0", "GetTask", `{"id":"x"}`, nil)
	if e := out["error"].(map[string]any); e["code"].(float64) != a2a.ErrCodeTaskNotFound {
		t.Errorf("query parameter: %v", out)
	}
}

func TestV1_WireShape(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		t.Append(a2a.AgentText("hi"))
		t.AddArtifact(a2a.Artifact{Parts: []a2a.Part{a2a.TextPart("out")}})
		return nil
	}), nil)
	out := rawCall(t, url, "SendMessage",
		`{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"hello"}]}}`, v1Header)
	task := out["result"].(map[string]any)["task"].(map[string]any)
	status := task["status"].(map[string]any)
	if status["state"] != "TASK_STATE_COMPLETED" {
		t.Errorf("state = %v", status["state"])
	}
	if ts, _ := status["timestamp"].(string); !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`).MatchString(ts) {
		t.Errorf("timestamp = %q, want UTC with milliseconds", ts)
	}
	if task["contextId"] == "" || task["id"] == "" {
		t.Errorf("task ids: %v", task)
	}
	history := task["history"].([]any)
	agent := history[1].(map[string]any)
	if agent["role"] != "ROLE_AGENT" || agent["messageId"] == "" || agent["taskId"] != task["id"] {
		t.Errorf("agent message = %v", agent)
	}
	part := agent["parts"].([]any)[0].(map[string]any)
	if part["text"] != "hi" || part["kind"] != nil || part["type"] != nil {
		t.Errorf("part = %v", part)
	}
	art := task["artifacts"].([]any)[0].(map[string]any)
	if art["artifactId"] == "" {
		t.Errorf("artifact = %v", art)
	}
}

func TestV1_SendMessageErrors(t *testing.T) {
	t.Parallel()
	url, c, _ := startV1(t, completing("ok"), nil)
	ctx := ctx5(t)

	_, err := c.SendTask(ctx, a2a.UserText("x"), a2a.WithTaskID("ghost"))
	wantCode(t, err, a2a.ErrCodeTaskNotFound, "TASK_NOT_FOUND")

	done, err := c.SendTask(ctx, a2a.UserText("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SendTask(ctx, a2a.UserText("again"), a2a.WithTaskID(done.ID))
	wantCode(t, err, a2a.ErrCodeUnsupportedOperation, "UNSUPPORTED_OPERATION")

	out := rawCall(t, url, "SendMessage", `{"message":{"role":"ROLE_USER","parts":[{"text":"x"}]}}`, v1Header)
	e := out["error"].(map[string]any)
	detail := e["data"].([]any)[0].(map[string]any)
	if e["code"].(float64) != a2a.ErrCodeInvalidParams || detail["@type"] != "type.googleapis.com/google.rpc.BadRequest" {
		t.Errorf("missing messageId: %v", out)
	}
	out = rawCall(t, url, "SendMessage", `{"message":{"messageId":"m","role":"ROLE_USER","parts":[{"text":"x","url":"y"}]}}`, v1Header)
	if out["error"] == nil {
		t.Errorf("a part with two contents was accepted: %v", out)
	}
	out = rawCall(t, url, "NoSuchMethod", `{}`, v1Header)
	if out["error"].(map[string]any)["code"].(float64) != a2a.ErrCodeMethodNotFound {
		t.Errorf("unknown method: %v", out)
	}
}

func TestV1_Streaming(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		t.SetStatus(a2a.TaskStateWorking, &a2a.Message{Role: a2a.RoleAgent, Parts: []a2a.Part{a2a.TextPart("thinking")}})
		id := t.AddArtifact(a2a.Artifact{Name: "report", Parts: []a2a.Part{a2a.TextPart("part 1")}})
		t.AppendArtifact(id, []a2a.Part{a2a.TextPart("part 2")}, true)
		t.SetStatus(a2a.TaskStateCompleted, nil)
		return nil
	}), nil)

	var kinds []string
	var last a2a.StreamResponse
	for ev, err := range c.SendStreamingMessage(ctx5(t), a2a.SendMessageRequest{Message: a2a.UserText("go")}) {
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case ev.Task != nil:
			kinds = append(kinds, "task:"+string(ev.Task.Status.State))
		case ev.StatusUpdate != nil:
			kinds = append(kinds, "status:"+string(ev.StatusUpdate.Status.State))
		case ev.ArtifactUpdate != nil:
			u := ev.ArtifactUpdate
			kinds = append(kinds, "artifact:"+u.Artifact.Parts[0].Text)
			if u.Append != (u.Artifact.Parts[0].Text == "part 2") {
				t.Errorf("append flag on %+v", u)
			}
		}
		last = ev
	}
	want := []string{
		"task:TASK_STATE_WORKING", "status:TASK_STATE_WORKING",
		"artifact:part 1", "artifact:part 2", "status:TASK_STATE_COMPLETED",
	}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v\nwant     %v", kinds, want)
	}
	if last.StatusUpdate == nil || last.StatusUpdate.TaskID == "" || last.StatusUpdate.ContextID == "" {
		t.Errorf("final event = %+v", last)
	}
}

// A Handler that assigns fields directly still streams: its changes are
// sent when it returns.
func TestV1_StreamingDirectAssignment(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		t.Artifacts = append(t.Artifacts, a2a.Artifact{Parts: []a2a.Part{a2a.TextPart("done")}})
		t.Status.State = a2a.TaskStateCompleted
		return nil
	}), nil)
	var artifactID string
	var final a2a.TaskState
	for ev, err := range c.SendStreamingMessage(ctx5(t), a2a.SendMessageRequest{Message: a2a.UserText("go")}) {
		if err != nil {
			t.Fatal(err)
		}
		if ev.ArtifactUpdate != nil {
			artifactID = ev.ArtifactUpdate.Artifact.ArtifactID
		}
		if ev.StatusUpdate != nil {
			final = ev.StatusUpdate.Status.State
		}
	}
	if artifactID == "" || final != a2a.TaskStateCompleted {
		t.Errorf("artifact %q, final state %q", artifactID, final)
	}
}

func TestV1_StreamingNotDeclared(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, nil, func(card *a2a.AgentCard) { card.Capabilities.Streaming = false })
	for _, err := range c.SendStreamingMessage(ctx5(t), a2a.SendMessageRequest{Message: a2a.UserText("go")}) {
		wantCode(t, err, a2a.ErrCodeUnsupportedOperation, "UNSUPPORTED_OPERATION")
		return
	}
	t.Fatal("no event")
}

func TestV1_ReturnImmediatelySubscribeCancel(t *testing.T) {
	t.Parallel()
	stopped := make(chan error, 1)
	_, c, _ := startV1(t, a2a.HandlerFunc(func(ctx context.Context, _ *a2a.Task) error {
		<-ctx.Done()
		stopped <- ctx.Err()
		return ctx.Err()
	}), nil)
	ctx := ctx5(t)

	task, err := c.SendTask(ctx, a2a.UserText("long job"), a2a.WithReturnImmediately())
	if err != nil {
		t.Fatal(err)
	}
	if task.Status.State != a2a.TaskStateWorking {
		t.Fatalf("state = %q, want working", task.Status.State)
	}

	events := make(chan a2a.StreamResponse, 8)
	subErr := make(chan error, 1)
	go func() {
		defer close(events)
		for ev, err := range c.SubscribeToTask(ctx, task.ID) {
			if err != nil {
				subErr <- err
				return
			}
			events <- ev
		}
	}()
	first := <-events
	if first.Task == nil || first.Task.ID != task.ID {
		t.Fatalf("first event = %+v, want the task", first)
	}

	canceled, err := c.CancelTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.Status.State != a2a.TaskStateCanceled {
		t.Errorf("cancel state = %q", canceled.Status.State)
	}
	if herr := <-stopped; !errors.Is(herr, context.Canceled) {
		t.Errorf("handler context: %v", herr)
	}
	var got []a2a.TaskState
	for ev := range events {
		if ev.StatusUpdate != nil {
			got = append(got, ev.StatusUpdate.Status.State)
		}
	}
	select {
	case serr := <-subErr:
		t.Fatal(serr)
	default:
	}
	if len(got) != 1 || got[0] != a2a.TaskStateCanceled {
		t.Errorf("subscription saw %v, want [canceled] then the end", got)
	}

	after, err := c.GetTask(ctx, task.ID, 0)
	if err != nil || after.Status.State != a2a.TaskStateCanceled {
		t.Errorf("after cancel: %+v, %v", after, err)
	}
	_, err = c.CancelTask(ctx, task.ID)
	wantCode(t, err, a2a.ErrCodeTaskNotCancelable, "TASK_NOT_CANCELABLE")
	for _, err := range c.SubscribeToTask(ctx, task.ID) {
		wantCode(t, err, a2a.ErrCodeUnsupportedOperation, "")
		break
	}
}

func TestV1_ListTasks(t *testing.T) {
	t.Parallel()
	url, c, _ := startV1(t, completing("artifact"), nil)
	ctx := ctx5(t)
	for i := range 5 {
		ctxID := "ctx-a"
		if i%2 == 1 {
			ctxID = "ctx-b"
		}
		if _, err := c.SendTask(ctx, a2a.UserText("t"), a2a.WithContextID(ctxID)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	two := 2
	var seen []time.Time
	req := a2a.ListTasksRequest{ContextID: "ctx-a", PageSize: &two}
	for page := 0; ; page++ {
		resp, err := c.ListTasks(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.TotalSize != 3 || resp.PageSize != 2 {
			t.Fatalf("page %d: total %d size %d", page, resp.TotalSize, resp.PageSize)
		}
		for _, task := range resp.Tasks {
			if task.ContextID != "ctx-a" || len(task.Artifacts) != 0 {
				t.Errorf("task %+v", task)
			}
			seen = append(seen, task.Status.Timestamp)
		}
		if resp.NextPageToken == "" {
			break
		}
		req.PageToken = resp.NextPageToken
	}
	if len(seen) != 3 || seen[0].Before(seen[1]) || seen[1].Before(seen[2]) {
		t.Errorf("order = %v, want 3 tasks newest first", seen)
	}

	resp, err := c.ListTasks(ctx, a2a.ListTasksRequest{IncludeArtifacts: true, Status: a2a.TaskStateCompleted})
	if err != nil || resp.TotalSize != 5 || len(resp.Tasks[0].Artifacts) != 1 || resp.NextPageToken != "" {
		t.Errorf("all completed: %+v, %v", resp, err)
	}

	out := rawCall(t, url, "ListTasks", `{}`, v1Header)
	result := out["result"].(map[string]any)
	if _, ok := result["nextPageToken"]; !ok {
		t.Error("nextPageToken must always be present")
	}
	for _, task := range result["tasks"].([]any) {
		if _, ok := task.(map[string]any)["artifacts"]; ok {
			t.Error("artifacts must be omitted without includeArtifacts")
		}
	}

	zero := 0
	_, err = c.ListTasks(ctx, a2a.ListTasksRequest{PageSize: &zero})
	wantCode(t, err, a2a.ErrCodeInvalidParams, "")
	_, err = c.ListTasks(ctx, a2a.ListTasksRequest{PageToken: "!!"})
	wantCode(t, err, a2a.ErrCodeInvalidParams, "")
}

func TestV1_OptionalFeatures(t *testing.T) {
	t.Parallel()
	_, c, srv := startV1(t, nil, func(card *a2a.AgentCard) {
		card.Capabilities.ExtendedAgentCard = true
		card.Capabilities.PushNotifications = true
	})
	ctx := ctx5(t)

	if srv.AgentCard().Capabilities.PushNotifications {
		t.Error("the card must not claim push notifications")
	}
	_, err := c.CreateTaskPushNotificationConfig(ctx, a2a.TaskPushNotificationConfig{TaskID: "t", URL: "https://hook"})
	wantCode(t, err, a2a.ErrCodePushNotificationNotSupported, "PUSH_NOTIFICATION_NOT_SUPPORTED")

	_, err = c.GetExtendedAgentCard(ctx)
	wantCode(t, err, a2a.ErrCodeExtendedAgentCardNotConfigured, "EXTENDED_AGENT_CARD_NOT_CONFIGURED")
	srv.ExtendedCard = &a2a.AgentCard{Name: "extended"}
	card, err := c.GetExtendedAgentCard(ctx)
	if err != nil || card.Name != "extended" {
		t.Errorf("extended card = %+v, %v", card, err)
	}

	_, plain, _ := startV1(t, nil, nil)
	_, err = plain.GetExtendedAgentCard(ctx)
	wantCode(t, err, a2a.ErrCodeUnsupportedOperation, "")
}

func TestV1_RequiredExtension(t *testing.T) {
	t.Parallel()
	const ext = "https://example.com/ext/geo/v1"
	url, c, _ := startV1(t, nil, func(card *a2a.AgentCard) {
		card.Capabilities.Extensions = []a2a.AgentExtension{{URI: ext, Required: true}}
	})
	_, err := c.SendTask(ctx5(t), a2a.UserText("x"))
	wantCode(t, err, a2a.ErrCodeExtensionSupportRequired, "EXTENSION_SUPPORT_REQUIRED")

	ok := a2a.NewClient(url, a2a.WithExtensions("https://other", ext))
	if _, err := ok.SendTask(ctx5(t), a2a.UserText("x")); err != nil {
		t.Fatal(err)
	}
}

func TestV1_HandlerPanicFailsTask(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, a2a.HandlerFunc(func(context.Context, *a2a.Task) error { panic("boom") }), nil)
	task, err := c.SendTask(ctx5(t), a2a.UserText("x"))
	if err != nil {
		t.Fatal(err)
	}
	if task.Status.State != a2a.TaskStateFailed || !strings.Contains(task.Status.Message.Text(), "boom") {
		t.Errorf("task = %+v", task.Status)
	}
}

func TestV1_CloseStopsBackgroundWork(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	defer ts.Close()
	srv := a2a.NewServer(v1Card(ts.URL), a2a.HandlerFunc(func(ctx context.Context, _ *a2a.Task) error {
		<-ctx.Done()
		return ctx.Err()
	}))
	mux.Handle("/", srv)
	c := a2a.NewClient(ts.URL)
	if _, err := c.SendTask(ctx5(t), a2a.UserText("x"), a2a.WithReturnImmediately()); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { _ = srv.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not stop the running handler")
	}
	_, err := c.SendTask(ctx5(t), a2a.UserText("y"))
	wantCode(t, err, a2a.ErrCodeInternalError, "")
}

func TestV1_NewClientFromCard(t *testing.T) {
	t.Parallel()
	var tenant string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Tenant string `json:"tenant"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		tenant = req.Params.Tenant
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"id":"t","status":{"state":"TASK_STATE_COMPLETED"}}}`))
	}))
	defer ts.Close()
	card := a2a.AgentCard{SupportedInterfaces: []a2a.AgentInterface{
		{URL: "grpc://nope", ProtocolBinding: a2a.BindingGRPC, ProtocolVersion: "1.0"},
		{URL: "http://old", ProtocolBinding: a2a.BindingJSONRPC, ProtocolVersion: "0.3"},
		{URL: ts.URL, ProtocolBinding: a2a.BindingJSONRPC, ProtocolVersion: "1.0", Tenant: "acme"},
	}}
	c, err := a2a.NewClientFromCard(card)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetTask(ctx5(t), "t", 0); err != nil {
		t.Fatal(err)
	}
	if tenant != "acme" {
		t.Errorf("tenant = %q, want acme", tenant)
	}
	if _, err := a2a.NewClientFromCard(a2a.AgentCard{Name: "x"}); err == nil {
		t.Error("a card without a JSON-RPC interface must be refused")
	}
}

func TestV1_PartJSON(t *testing.T) {
	t.Parallel()
	data, err := a2a.DataPart(map[string]int{"n": 1})
	if err != nil {
		t.Fatal(err)
	}
	parts := []a2a.Part{
		a2a.TextPart(""),
		a2a.FilePart("a.bin", "application/octet-stream", []byte{0, 1, 2}),
		a2a.URLPart("https://x/y.pdf", "y.pdf", "application/pdf"),
		data,
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`{"text":""}`)) || !bytes.Contains(raw, []byte(`"raw":"AAEC"`)) {
		t.Errorf("encoded = %s", raw)
	}
	var back []a2a.Part
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	kinds := []string{"text", "raw", "url", "data"}
	types := []string{"text", "file", "file", "data"}
	for i, p := range back {
		if p.Kind() != kinds[i] || p.Type != types[i] {
			t.Errorf("part %d: kind %q type %q", i, p.Kind(), p.Type)
		}
	}
	if !bytes.Equal(back[1].Raw, []byte{0, 1, 2}) || back[2].URL != "https://x/y.pdf" || string(back[3].Data) != `{"n":1}` {
		t.Errorf("round trip = %+v", back)
	}
	for _, bad := range []string{`{}`, `{"text":"a","data":1}`, `{"raw":"***"}`} {
		var p a2a.Part
		if json.Unmarshal([]byte(bad), &p) == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	// URL-safe Base64 without padding is read too.
	var p a2a.Part
	if err := json.Unmarshal([]byte(`{"raw":"-_8"}`), &p); err != nil || !bytes.Equal(p.Raw, []byte{0xfb, 0xff}) {
		t.Errorf("url-safe raw = %v, %v", p.Raw, err)
	}
}

// Clients of the pre-1.0 protocol keep working against the server.
func TestV1_LegacyWire(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		if len(t.History) == 1 {
			t.Append(a2a.AgentText("more?"))
			t.Status.State = a2a.TaskInputRequired
			return nil
		}
		t.Append(a2a.AgentText("done"))
		return nil
	}), nil)

	out := rawCall(t, url, "tasks/send",
		`{"id":"mine","sessionId":"s1","message":{"role":"user","parts":[{"type":"text","text":"hi"}]}}`, nil)
	task := out["result"].(map[string]any)
	if task["id"] != "mine" || task["sessionId"] != "s1" || task["status"].(map[string]any)["state"] != "input-required" {
		t.Fatalf("legacy send = %v", out)
	}
	msg := task["history"].([]any)[1].(map[string]any)
	part := msg["parts"].([]any)[0].(map[string]any)
	if msg["role"] != "agent" || part["type"] != "text" || part["text"] != "more?" {
		t.Errorf("legacy message = %v", msg)
	}

	out = rawCall(t, url, "tasks/send", `{"id":"mine","message":{"role":"user","parts":[{"type":"text","text":"yes"}]}}`, nil)
	if out["result"].(map[string]any)["status"].(map[string]any)["state"] != "completed" {
		t.Fatalf("second legacy send = %v", out)
	}
	out = rawCall(t, url, "tasks/send", `{"id":"mine","message":{"role":"user","parts":[{"type":"text","text":"again"}]}}`, nil)
	if e := out["error"].(map[string]any); e["code"].(float64) != a2a.ErrCodeInvalidTaskState {
		t.Errorf("legacy terminal = %v", out)
	}
	out = rawCall(t, url, "tasks/get", `{"id":"mine","historyLength":1}`, nil)
	if h := out["result"].(map[string]any)["history"].([]any); len(h) != 1 {
		t.Errorf("legacy get history = %v", h)
	}

	// The task is the same one the 1.0 methods see.
	out = rawCall(t, url, "GetTask", `{"id":"mine"}`, v1Header)
	if out["result"].(map[string]any)["status"].(map[string]any)["state"] != "TASK_STATE_COMPLETED" {
		t.Errorf("1.0 view = %v", out)
	}
}
