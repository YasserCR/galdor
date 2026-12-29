package a2a_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/a2a"
)

// errorOf returns the code and the first detail of a JSON-RPC error
// reply, failing when the reply is not an error.
func errorOf(t *testing.T, out map[string]any) (float64, map[string]any) {
	t.Helper()
	e, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("reply = %v, want an error", out)
	}
	var detail map[string]any
	if d, ok := e["data"].([]any); ok && len(d) > 0 {
		detail, _ = d[0].(map[string]any)
	}
	return e["code"].(float64), detail
}

// violatedField returns the field of a BadRequest detail.
func violatedField(detail map[string]any) string {
	if detail == nil {
		return ""
	}
	fv, _ := detail["fieldViolations"].([]any)
	if len(fv) == 0 {
		return ""
	}
	f, _ := fv[0].(map[string]any)["field"].(string)
	return f
}

// inputThenDone asks for input on the first turn and completes on the
// next.
func inputThenDone() a2a.Handler {
	return a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		if len(t.History) == 1 {
			t.Status.State = a2a.TaskStateInputRequired
			return nil
		}
		t.Status.State = a2a.TaskStateCompleted
		return nil
	})
}

func TestServer_RejectsOtherHTTPMethods(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, nil, nil)
	req, _ := http.NewRequest(http.MethodPut, url, strings.NewReader("{}"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, POST" {
		t.Errorf("PUT = %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
}

func TestServer_InvalidRequestEnvelope(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, nil, nil)
	for _, body := range []string{
		`{"jsonrpc":"1.0","id":3,"method":"GetTask","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"params":{}}`,
	} {
		resp, err := http.Post(url, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if code, _ := errorOf(t, out); code != a2a.ErrCodeInvalidRequest || out["id"] != float64(3) {
			t.Errorf("%s: reply = %v, want -32600 with the request id", body, out)
		}
	}
}

func TestServer_VersionWithoutMinorRefused(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, nil, nil)
	out := rawCall(t, url, "GetTask", `{"id":"x"}`, map[string]string{"A2A-Version": "1"})
	if code, _ := errorOf(t, out); code != a2a.ErrCodeVersionNotSupported {
		t.Errorf("A2A-Version 1: %v, want -32009", out)
	}
}

func TestServer_InvalidParams(t *testing.T) {
	t.Parallel()
	url, c, _ := startV1(t, inputThenDone(), nil)
	open, err := c.SendTask(ctx5(t), a2a.UserText("start"))
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("c", 513)
	msg := func(fields string) string {
		return `{"message":{"messageId":"m","parts":[{"text":"x"}]` + fields + `}}`
	}
	cases := []struct {
		method, params string
		field          string // the BadRequest field, "" when not checked
	}{
		{"SendMessage", `[]`, "params"},
		{"SendMessage", `{"message":{"messageId":"m","role":"ROLE_USER","parts":[]}}`, "message.parts"},
		{"SendMessage", msg(`,"role":"ROLE_AGENT"`), "message.role"},
		{"SendMessage", msg(`,"role":"ROLE_USER","contextId":"` + long + `"`), "message.contextId"},
		{"SendStreamingMessage", `[]`, "params"},
		{"SendStreamingMessage", `{"message":{"messageId":"m","role":"ROLE_USER","parts":[]}}`, "message.parts"},
		{"SubscribeToTask", `[]`, "params"},
		{"SubscribeToTask", `{}`, "id"},
		{"GetTask", `[]`, "params"},
		{"GetTask", `{}`, "id"},
		{"GetTask", `{"id":"` + open.ID + `","historyLength":-1}`, "historyLength"},
		{"CancelTask", `[]`, "params"},
		{"CancelTask", `{}`, "id"},
		{"ListTasks", `[]`, "params"},
		{"ListTasks", `{"status":"TASK_STATE_BOGUS"}`, "status"},
		{"ListTasks", `{"historyLength":-2}`, "historyLength"},
		{"ListTasks", `{"pageToken":"` + base64.RawURLEncoding.EncodeToString([]byte("no-separator")) + `"}`, "pageToken"},
		{"ListTasks", `{"pageToken":"` + base64.RawURLEncoding.EncodeToString([]byte("soon:t1")) + `"}`, "pageToken"},
	}
	for _, tc := range cases {
		out := rawCall(t, url, tc.method, tc.params, v1Header)
		code, detail := errorOf(t, out)
		if code != a2a.ErrCodeInvalidParams {
			t.Errorf("%s %s: code %v, want -32602", tc.method, tc.params, code)
			continue
		}
		if got := violatedField(detail); got != tc.field {
			t.Errorf("%s %s: field %q, want %q", tc.method, tc.params, got, tc.field)
		}
	}
}

func TestServer_UnknownTaskIsNotFound(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, nil, nil)
	for _, method := range []string{"CancelTask", "SubscribeToTask", "GetTask"} {
		out := rawCall(t, url, method, `{"id":"ghost"}`, v1Header)
		code, detail := errorOf(t, out)
		if code != a2a.ErrCodeTaskNotFound || detail["reason"] != "TASK_NOT_FOUND" {
			t.Errorf("%s: %v, want TASK_NOT_FOUND", method, out)
		}
		if md, _ := detail["metadata"].(map[string]any); md["taskId"] != "ghost" {
			t.Errorf("%s: metadata = %v, want the task id", method, detail["metadata"])
		}
	}
}

func TestServer_SubscribeRequiresStreaming(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, nil, func(card *a2a.AgentCard) { card.Capabilities.Streaming = false })
	err := firstStreamErr(t, c.SubscribeToTask(ctx5(t), "any"))
	wantCode(t, err, a2a.ErrCodeUnsupportedOperation, "UNSUPPORTED_OPERATION")
}

func TestServer_StreamingToFinishedTaskRefused(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, completing("ok"), nil)
	done, err := c.SendTask(ctx5(t), a2a.UserText("x"))
	if err != nil {
		t.Fatal(err)
	}
	m := a2a.UserText("more")
	m.TaskID = done.ID
	err = firstStreamErr(t, c.SendStreamingMessage(ctx5(t), a2a.SendMessageRequest{Message: m}))
	wantCode(t, err, a2a.ErrCodeUnsupportedOperation, "UNSUPPORTED_OPERATION")
}

// A streaming request sent as a notification, without an id, gets
// frames whose id is null.
func TestServer_StreamWithoutRequestID(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, completing("ok"), nil)
	body := `{"jsonrpc":"2.0","method":"SendStreamingMessage","params":{"message":{"messageId":"m","role":"ROLE_USER","parts":[{"text":"x"}]}}}`
	req, _ := http.NewRequestWithContext(ctx5(t), http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("A2A-Version", "1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type = %q", ct)
	}
	frames := 0
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			t.Fatal(err)
		}
		if id, present := frame["id"]; !present || id != nil {
			t.Errorf("frame id = %v (present %v), want null", id, present)
		}
		frames++
	}
	if frames == 0 {
		t.Error("no frames")
	}
}

func TestServer_GetTaskZeroHistory(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, completing("ok"), nil)
	ctx := ctx5(t)
	task, err := c.SendTask(ctx, a2a.UserText("x"))
	if err != nil {
		t.Fatal(err)
	}
	if len(task.History) == 0 {
		t.Fatal("the task has no history to trim")
	}
	got, err := c.GetTask(ctx, task.ID, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.History) != 0 {
		t.Errorf("history = %d messages, want none", len(got.History))
	}
}

func TestServer_ListTasksFilters(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, inputThenDone(), nil)
	ctx := ctx5(t)
	waiting, err := c.SendTask(ctx, a2a.UserText("a"))
	if err != nil {
		t.Fatal(err)
	}
	finished, err := c.SendTask(ctx, a2a.UserText("b"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SendTask(ctx, a2a.UserText("c"), a2a.WithTaskID(finished.ID)); err != nil {
		t.Fatal(err)
	}

	resp, err := c.ListTasks(ctx, a2a.ListTasksRequest{Status: a2a.TaskStateInputRequired})
	if err != nil {
		t.Fatal(err)
	}
	if resp.TotalSize != 1 || resp.Tasks[0].ID != waiting.ID {
		t.Errorf("input-required tasks = %+v, want only %s", resp.Tasks, waiting.ID)
	}

	for _, tc := range []struct {
		after time.Time
		want  int
	}{
		{time.Now().Add(-time.Hour), 2},
		{time.Now().Add(time.Hour), 0},
	} {
		resp, err = c.ListTasks(ctx, a2a.ListTasksRequest{StatusTimestampAfter: &tc.after})
		if err != nil {
			t.Fatal(err)
		}
		if resp.TotalSize != tc.want || len(resp.Tasks) != tc.want {
			t.Errorf("tasks after %v: %d, want %d", tc.after, resp.TotalSize, tc.want)
		}
	}
}

// TestServer_ListTasksAfterPublishedTimestamp passes back the timestamp a
// task was published with: tasks updated at that instant are not "after"
// it, even though the server's clock reading had sub-millisecond digits.
func TestServer_ListTasksAfterPublishedTimestamp(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, inputThenDone(), nil)
	ctx := ctx5(t)
	for _, text := range []string{"a", "b", "c"} {
		if _, err := c.SendTask(ctx, a2a.UserText(text)); err != nil {
			t.Fatal(err)
		}
	}
	all, err := c.ListTasks(ctx, a2a.ListTasksRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Tasks) != 3 {
		t.Fatalf("tasks = %d, want 3", len(all.Tasks))
	}
	for _, task := range all.Tasks {
		ts := task.Status.Timestamp
		if !ts.Equal(ts.Truncate(time.Millisecond)) {
			t.Fatalf("published timestamp %v has sub-millisecond digits", ts)
		}
		resp, err := c.ListTasks(ctx, a2a.ListTasksRequest{StatusTimestampAfter: &ts})
		if err != nil {
			t.Fatal(err)
		}
		for _, got := range resp.Tasks {
			if !got.Status.Timestamp.After(ts) {
				t.Errorf("after %v: got task %s at %v, which is not after it", ts, got.ID, got.Status.Timestamp)
			}
		}
		earlier := ts.Add(-time.Millisecond)
		resp, err = c.ListTasks(ctx, a2a.ListTasksRequest{StatusTimestampAfter: &earlier})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, got := range resp.Tasks {
			found = found || got.ID == task.ID
		}
		if !found {
			t.Errorf("after %v: task %s at %v is missing", earlier, task.ID, ts)
		}
	}
}

func TestServer_ContinuingMessageAddsMetadata(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, inputThenDone(), nil)
	ctx := ctx5(t)
	first, err := c.SendTask(ctx, a2a.UserText("a"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Metadata != nil {
		t.Fatalf("metadata = %v, want none", first.Metadata)
	}
	second, err := c.SendTask(ctx, a2a.UserText("b"), a2a.WithTaskID(first.ID), a2a.WithMetadata(map[string]any{"k": "v"}))
	if err != nil {
		t.Fatal(err)
	}
	if second.Metadata["k"] != "v" {
		t.Errorf("metadata = %v, want k=v", second.Metadata)
	}
}

// An artifact from an earlier turn is not sent again when a later turn
// streams.
func TestServer_StreamSkipsEarlierArtifacts(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		if len(t.History) == 1 {
			t.Artifacts = append(t.Artifacts, a2a.Artifact{Name: "draft", Parts: []a2a.Part{a2a.TextPart("v1")}})
			t.Status.State = a2a.TaskStateInputRequired
			return nil
		}
		t.Artifacts = append(t.Artifacts, a2a.Artifact{Name: "final", Parts: []a2a.Part{a2a.TextPart("v2")}})
		return nil
	}), nil)
	ctx := ctx5(t)
	first, err := c.SendTask(ctx, a2a.UserText("a"))
	if err != nil {
		t.Fatal(err)
	}
	m := a2a.UserText("b")
	m.TaskID = first.ID
	var names []string
	for ev, err := range c.SendStreamingMessage(ctx, a2a.SendMessageRequest{Message: m}) {
		if err != nil {
			t.Fatal(err)
		}
		if ev.ArtifactUpdate != nil {
			names = append(names, ev.ArtifactUpdate.Artifact.Name)
		}
	}
	if strings.Join(names, ",") != "final" {
		t.Errorf("streamed artifacts = %v, want [final]", names)
	}
}

// A Handler that keeps reporting after its task was canceled does not
// overwrite the canceled state.
func TestServer_UpdatesAfterCancelIgnored(t *testing.T) {
	t.Parallel()
	reported := make(chan struct{})
	_, c, _ := startV1(t, a2a.HandlerFunc(func(ctx context.Context, t *a2a.Task) error {
		<-ctx.Done()
		t.SetStatus(a2a.TaskStateWorking, nil)
		t.AddArtifact(a2a.Artifact{Parts: []a2a.Part{a2a.TextPart("late")}})
		close(reported)
		return nil
	}), nil)
	ctx := ctx5(t)
	task, err := c.SendTask(ctx, a2a.UserText("x"), a2a.WithReturnImmediately())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.CancelTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reported:
	case <-ctx.Done():
		t.Fatal("the handler did not return")
	}
	got, err := c.GetTask(ctx, task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.State != a2a.TaskStateCanceled || len(got.Artifacts) != 0 {
		t.Errorf("task = %s with %d artifacts, want canceled with none", got.Status.State, len(got.Artifacts))
	}
}

func TestServer_ClosedServerRefusesLookups(t *testing.T) {
	t.Parallel()
	_, c, srv := startV1(t, completing("ok"), nil)
	task, err := c.SendTask(ctx5(t), a2a.UserText("x"))
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Close()
	_, err = c.GetTask(ctx5(t), task.ID, 0)
	wantCode(t, err, a2a.ErrCodeInternalError, "")
}

func TestServer_LegacyErrors(t *testing.T) {
	t.Parallel()
	url, _, _ := startV1(t, nil, nil)
	cases := []struct {
		method, params string
		code           float64
		message        string
	}{
		{"tasks/send", `[]`, a2a.ErrCodeInvalidParams, "decode params"},
		{"tasks/send", `{"message":{"role":"user","parts":[{"type":"video"}]}}`, a2a.ErrCodeInvalidParams, `unknown part type "video"`},
		{"tasks/send", `{"message":{"role":"user","parts":[]}}`, a2a.ErrCodeInvalidParams, "At least one part is required"},
		{"tasks/get", `[]`, a2a.ErrCodeInvalidParams, "decode params"},
		{"tasks/get", `{}`, a2a.ErrCodeInvalidParams, "id is required"},
		{"tasks/get", `{"id":"ghost"}`, a2a.ErrCodeTaskNotFound, "Task not found"},
	}
	for _, tc := range cases {
		out := rawCall(t, url, tc.method, tc.params, nil)
		e, ok := out["error"].(map[string]any)
		if !ok {
			t.Errorf("%s %s: reply = %v, want an error", tc.method, tc.params, out)
			continue
		}
		if e["code"].(float64) != tc.code || !strings.Contains(e["message"].(string), tc.message) {
			t.Errorf("%s %s: error = %v, want %v containing %q", tc.method, tc.params, e, tc.code, tc.message)
		}
	}
	out := rawCall(t, url, "tasks/get", `{"id":"ghost"}`, nil)
	if d, _ := out["error"].(map[string]any)["data"].(map[string]any); d["detail"] != "ghost" {
		t.Errorf("legacy not-found data = %v, want the task id", out["error"])
	}
}

// A pre-1.0 client may move a task to another session, and reads files,
// data, status messages and artifacts in its own wire format.
func TestServer_LegacyPartsAndSession(t *testing.T) {
	t.Parallel()
	received := make(chan []a2a.Part, 2)
	url, _, _ := startV1(t, a2a.HandlerFunc(func(_ context.Context, t *a2a.Task) error {
		received <- t.History[len(t.History)-1].Parts
		if len(t.History) == 1 {
			t.Status = a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{
				Role: a2a.RoleAgent, Parts: []a2a.Part{a2a.TextPart("need more")},
			}}
			return nil
		}
		data, _ := a2a.DataPart(map[string]int{"n": 1})
		t.Artifacts = append(t.Artifacts, a2a.Artifact{Name: "out", Description: "files", Parts: []a2a.Part{
			a2a.FilePart("a.bin", "application/octet-stream", []byte{1, 2, 3}),
			a2a.URLPart("https://x/y.pdf", "y.pdf", "application/pdf"),
			data,
		}})
		return nil
	}), nil)

	out := rawCall(t, url, "tasks/send", `{"id":"L1","sessionId":"s1","message":{"role":"user","parts":[`+
		`{"type":"file","file":{"name":"a.txt","mimeType":"text/plain","bytes":"aGk="}},`+
		`{"type":"file","file":{"uri":"https://x/doc"}},`+
		`{"type":"data","data":{"k":1}}]}}`, nil)
	task := out["result"].(map[string]any)
	status := task["status"].(map[string]any)
	if status["state"] != "input-required" || status["message"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] != "need more" {
		t.Fatalf("first turn = %v", out)
	}
	seen := <-received
	if len(seen) != 3 || string(seen[0].Raw) != "hi" || seen[0].Filename != "a.txt" ||
		seen[1].URL != "https://x/doc" || string(seen[2].Data) != `{"k":1}` {
		t.Errorf("parts seen by the handler = %+v", seen)
	}

	out = rawCall(t, url, "tasks/send", `{"id":"L1","sessionId":"s2","message":{"role":"user","parts":[{"type":"text","text":"go"}]}}`, nil)
	task = out["result"].(map[string]any)
	if task["sessionId"] != "s2" {
		t.Errorf("sessionId = %v, want s2", task["sessionId"])
	}
	parts := task["artifacts"].([]any)[0].(map[string]any)["parts"].([]any)
	raw := parts[0].(map[string]any)
	url0 := parts[1].(map[string]any)
	data := parts[2].(map[string]any)
	if raw["type"] != "file" || raw["file"].(map[string]any)["bytes"] != "AQID" ||
		url0["type"] != "file" || url0["file"].(map[string]any)["uri"] != "https://x/y.pdf" ||
		data["type"] != "data" || data["data"].(map[string]any)["n"] != float64(1) {
		t.Errorf("legacy artifact parts = %v", parts)
	}
}

// A ListTasks page token from the server's own pagination is a valid
// cursor even when it names a time in the past.
func TestServer_ListTasksCursorPastEnd(t *testing.T) {
	t.Parallel()
	_, c, _ := startV1(t, completing("ok"), nil)
	ctx := ctx5(t)
	if _, err := c.SendTask(ctx, a2a.UserText("x")); err != nil {
		t.Fatal(err)
	}
	old := base64.RawURLEncoding.EncodeToString([]byte("1:zzz"))
	resp, err := c.ListTasks(ctx, a2a.ListTasksRequest{PageToken: old})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Tasks) != 0 || resp.TotalSize != 1 || resp.NextPageToken != "" {
		t.Errorf("page after the oldest task = %+v", resp)
	}
}
