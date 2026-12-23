package a2a

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

func TestRejectCrossHostRedirect(t *testing.T) {
	t.Parallel()
	req := func(raw string) *http.Request {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	if err := rejectCrossHostRedirect(req("http://a/x"), nil); err != nil {
		t.Errorf("no prior request: %v", err)
	}
	if err := rejectCrossHostRedirect(req("http://a/y"), []*http.Request{req("http://a/x")}); err != nil {
		t.Errorf("same host: %v", err)
	}
	err := rejectCrossHostRedirect(req("http://169.254.169.254/"), []*http.Request{req("http://a/x")})
	if err == nil || !strings.Contains(err.Error(), "cross-host redirect") {
		t.Errorf("other host: %v", err)
	}
}

func TestReadLineLimit(t *testing.T) {
	t.Parallel()
	// A small buffer forces the line to arrive in several chunks.
	br := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 40)+"\nok\n"), 16)
	if _, err := readLine(br, 32); err == nil || !strings.Contains(err.Error(), "event exceeds") {
		t.Fatalf("overlong line: %v", err)
	}
	br = bufio.NewReaderSize(strings.NewReader(strings.Repeat("y", 40)+"\n"), 16)
	line, err := readLine(br, 64)
	if err != nil || string(line) != strings.Repeat("y", 40) {
		t.Errorf("chunked line = %q, %v", line, err)
	}
}

func TestSSEEvents(t *testing.T) {
	t.Parallel()
	collect := func(body string) ([]string, error) {
		var out []string
		for data, err := range sseEvents(strings.NewReader(body)) {
			if err != nil {
				return out, err
			}
			out = append(out, string(data))
		}
		return out, nil
	}
	cases := []struct {
		name, body string
		want       []string
	}{
		{"one event", "data: a\n\n", []string{"a"}},
		{"multi-line data", "data: a\ndata: b\n\n", []string{"a\nb"}},
		{"no space after colon", "data:a\n\n", []string{"a"}},
		{"other fields ignored", "event: x\nid: 1\ndata: a\n\n", []string{"a"}},
		{"blank lines without data", "\n\n\ndata: a\n\n\n", []string{"a"}},
		{"final event without blank line", "data: a\n\ndata: b", []string{"a", "b"}},
		{"empty", "", nil},
	}
	for _, tc := range cases {
		got, err := collect(tc.body)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if strings.Join(got, "|") != strings.Join(tc.want, "|") || len(got) != len(tc.want) {
			t.Errorf("%s: events = %q, want %q", tc.name, got, tc.want)
		}
	}

	// An unterminated final line that exactly fills the read buffer
	// still delivers its event.
	big := strings.Repeat("x", 64<<10-len("data: "))
	got, err := collect("data: " + big)
	if err != nil || len(got) != 1 || got[0] != big {
		t.Errorf("buffer-sized final event: %d events, %v", len(got), err)
	}

	// A read error ends the sequence with that error.
	boom := errors.New("boom")
	var gotErr error
	for _, err := range sseEvents(iotest.ErrReader(boom)) {
		gotErr = err
	}
	if !errors.Is(gotErr, boom) {
		t.Errorf("read error = %v, want boom", gotErr)
	}

	// Stopping early yields nothing more, including a pending final event.
	n := 0
	for range sseEvents(strings.NewReader("data: a\n\ndata: b\n\ndata: c")) {
		n++
		break
	}
	if n != 1 {
		t.Errorf("events after break = %d, want 1", n)
	}
}

func TestReadCapped(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	if _, err := readCapped(iotest.ErrReader(boom)); !errors.Is(err, boom) {
		t.Errorf("read error = %v", err)
	}
	b, err := readCapped(strings.NewReader("small"))
	if err != nil || string(b) != "small" {
		t.Errorf("small body = %q, %v", b, err)
	}
}

func TestHostAttrs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want map[string]string
	}{
		{"", map[string]string{}},
		{"agent.example", map[string]string{"server.address": "agent.example"}},
		{"agent.example:8443", map[string]string{"server.address": "agent.example", "server.port": "8443"}},
		{"agent.example:http", map[string]string{"server.address": "agent.example"}},
	}
	for _, tc := range cases {
		got := map[string]string{}
		for _, kv := range hostAttrs(tc.in) {
			got[string(kv.Key)] = kv.Value.String()
		}
		if len(got) != len(tc.want) {
			t.Errorf("%q: attrs = %v, want %v", tc.in, got, tc.want)
			continue
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%q: %s = %q, want %q", tc.in, k, got[k], v)
			}
		}
	}
}

func TestToLegacyTask(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	status := AgentText("thinking")
	task := Task{
		ID: "t", ContextID: "c",
		Status: TaskStatus{State: TaskStateUnspecified, Message: &status, Timestamp: ts},
		Artifacts: []Artifact{{
			Name: "a", Description: "d", Metadata: map[string]any{"k": "v"},
			Parts: []Part{
				FilePart("f.bin", "application/octet-stream", []byte{0xff}),
				URLPart("https://x/y", "y", "text/html"),
				{Data: json.RawMessage(`{"n":1}`)},
				TextPart("t"),
			},
		}},
	}
	lt := toLegacyTask(task)
	if lt.Status.State != "unknown" {
		t.Errorf("state = %q, want unknown", lt.Status.State)
	}
	if lt.Status.Timestamp == nil || !lt.Status.Timestamp.Equal(ts) {
		t.Errorf("timestamp = %v", lt.Status.Timestamp)
	}
	if lt.Status.Message == nil || lt.Status.Message.Role != "agent" || lt.Status.Message.Parts[0].Text != "thinking" {
		t.Errorf("status message = %+v", lt.Status.Message)
	}
	if len(lt.Artifacts) != 1 {
		t.Fatalf("artifacts = %+v", lt.Artifacts)
	}
	a := lt.Artifacts[0]
	if a.Name != "a" || a.Description != "d" || a.Metadata["k"] != "v" || len(a.Parts) != 4 {
		t.Fatalf("artifact = %+v", a)
	}
	p := a.Parts
	if p[0].Type != "file" || p[0].File.Bytes != "/w==" || p[0].File.Name != "f.bin" || p[0].File.MimeType != "application/octet-stream" {
		t.Errorf("raw part = %+v %+v", p[0], p[0].File)
	}
	if p[1].Type != "file" || p[1].File.URI != "https://x/y" || p[1].File.Bytes != "" {
		t.Errorf("url part = %+v %+v", p[1], p[1].File)
	}
	if p[2].Type != "data" || string(p[2].Data) != `{"n":1}` {
		t.Errorf("data part = %+v", p[2])
	}
	if p[3].Type != "text" || p[3].Text != "t" {
		t.Errorf("text part = %+v", p[3])
	}

	// A task without a timestamp or status message carries neither.
	bare := toLegacyTask(Task{ID: "b", Status: TaskStatus{State: TaskStateRejected}})
	if bare.Status.State != "failed" || bare.Status.Timestamp != nil || bare.Status.Message != nil {
		t.Errorf("bare status = %+v", bare.Status)
	}
}

func TestFromLegacyMessage(t *testing.T) {
	t.Parallel()
	m, err := fromLegacyMessage(legacyMessage{Role: "user", Parts: []legacyPart{
		{Type: "data", Data: json.RawMessage(`[1]`), Metadata: map[string]any{"k": "v"}},
		{Type: "file", File: &legacyFile{Name: "a", MimeType: "text/plain", Bytes: "aGk"}},
		{Type: "file", File: &legacyFile{URI: "https://x"}},
		{Type: "file", File: &legacyFile{Name: "empty"}},
		{Text: "untyped"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Role != RoleUser || len(m.Parts) != 5 {
		t.Fatalf("message = %+v", m)
	}
	p := m.Parts
	if p[0].Kind() != "data" || string(p[0].Data) != "[1]" || p[0].Metadata["k"] != "v" {
		t.Errorf("data part = %+v", p[0])
	}
	if p[1].Kind() != "raw" || string(p[1].Raw) != "hi" || p[1].Filename != "a" || p[1].MediaType != "text/plain" {
		t.Errorf("bytes part = %+v", p[1])
	}
	if p[2].Kind() != "url" || p[2].URL != "https://x" {
		t.Errorf("uri part = %+v", p[2])
	}
	if p[3].Kind() != "raw" || p[3].Raw == nil || len(p[3].Raw) != 0 {
		t.Errorf("empty file part = %+v, want empty raw content", p[3])
	}
	if p[4].Kind() != "text" || p[4].Text != "untyped" {
		t.Errorf("untyped part = %+v", p[4])
	}

	agent, err := fromLegacyMessage(legacyMessage{Role: "agent", Parts: []legacyPart{{Type: "text", Text: "x"}}})
	if err != nil || agent.Role != RoleAgent {
		t.Errorf("agent message = %+v, %v", agent, err)
	}

	bad := []struct {
		part legacyPart
		want string
	}{
		{legacyPart{Type: "data"}, "parts[0]: data part without data"},
		{legacyPart{Type: "file"}, "parts[0]: file part without file"},
		{legacyPart{Type: "file", File: &legacyFile{Bytes: "***"}}, "parts[0]: file bytes"},
		{legacyPart{Type: "image"}, `parts[0]: unknown part type "image"`},
	}
	for _, tc := range bad {
		_, err := fromLegacyMessage(legacyMessage{Role: "user", Parts: []legacyPart{tc.part}})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err = %v, want %q", tc.part, err, tc.want)
		}
	}
}

func TestTrimHistory(t *testing.T) {
	t.Parallel()
	three := []Message{UserText("1"), AgentText("2"), UserText("3")}
	intp := func(n int) *int { return &n }
	cases := []struct {
		n    *int
		want []string
	}{
		{nil, []string{"1", "2", "3"}},
		{intp(0), nil},
		{intp(-1), nil},
		{intp(2), []string{"2", "3"}},
		{intp(5), []string{"1", "2", "3"}},
	}
	for _, tc := range cases {
		task := Task{History: append([]Message(nil), three...)}
		trimHistory(&task, tc.n)
		got := make([]string, 0, len(task.History))
		for _, m := range task.History {
			got = append(got, m.Text())
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("n=%v: history = %v, want %v", tc.n, got, tc.want)
		}
	}
}

func TestBeforeOrdersByTimeThenID(t *testing.T) {
	t.Parallel()
	now := time.Now()
	at := func(id string, ts time.Time) Task { return Task{ID: id, Status: TaskStatus{Timestamp: ts}} }
	if !before(at("b", now), at("a", now.Add(-time.Second))) {
		t.Error("a newer task must come first")
	}
	if !before(at("a", now), at("b", now)) || before(at("b", now), at("a", now)) {
		t.Error("tasks at the same time must be ordered by id")
	}
}

func TestDecodeCursor(t *testing.T) {
	t.Parallel()
	want := pageCursor{ts: time.Unix(0, 1234567890).UTC(), id: "task:with:colons"}
	got, ok := decodeCursor(encodeCursor(want))
	if !ok || !got.ts.Equal(want.ts) || got.id != want.id {
		t.Errorf("round trip = %+v, %v", got, ok)
	}
	for _, bad := range []string{"!!", "bm8tY29sb24", "eDp5"} { // not base64, "no-colon", "x:y"
		if _, ok := decodeCursor(bad); ok {
			t.Errorf("%q decoded", bad)
		}
	}
}

func TestSuccessReplyUnencodableResult(t *testing.T) {
	t.Parallel()
	reply := successReply(json.RawMessage(`9`), map[string]any{"f": func() {}})
	if reply.Error == nil || reply.Error.Code != ErrCodeInternalError || string(reply.ID) != "9" || reply.Result != nil {
		t.Errorf("reply = %+v", reply)
	}
}

func TestErrorHelpers(t *testing.T) {
	t.Parallel()
	var nilErr *Error
	if nilErr.Error() != "" {
		t.Errorf("nil Error() = %q", nilErr.Error())
	}
	cases := []struct {
		data, want string
	}{
		{``, ""},
		{`{"not":"a list"}`, ""},
		{`[{"@type":"` + badRequestType + `"}]`, ""},
		{`[{"@type":"` + badRequestType + `"},{"@type":"` + errorInfoType + `","reason":"TASK_NOT_FOUND"}]`, "TASK_NOT_FOUND"},
	}
	for _, tc := range cases {
		e := &Error{Code: 1, Data: json.RawMessage(tc.data)}
		if got := e.Reason(); got != tc.want {
			t.Errorf("Reason(%s) = %q, want %q", tc.data, got, tc.want)
		}
	}
}

func TestSameVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want bool
	}{
		{"1.0", "1.0", true},
		{"1.0.3", "1.0", true},
		{" 1.0 ", "1.0", true},
		{"1.1", "1.0", false},
		{"1", "1", false},
		{"", "", false},
	}
	for _, tc := range cases {
		if got := sameVersion(tc.a, tc.b); got != tc.want {
			t.Errorf("sameVersion(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestPartConstructorsAndDecoding(t *testing.T) {
	t.Parallel()
	if _, err := DataPart(func() {}); err == nil {
		t.Error("DataPart of a function succeeded")
	}
	if p := FilePart("f", "x/y", nil); p.Kind() != "raw" || p.Raw == nil {
		t.Errorf("FilePart(nil) = %+v, want an empty raw part", p)
	}
	var p Part
	if err := json.Unmarshal([]byte(`{"raw":""}`), &p); err != nil || p.Kind() != "raw" || len(p.Raw) != 0 {
		t.Errorf(`{"raw":""} = %+v, %v`, p, err)
	}
	for _, bad := range []string{`[1]`, `"text"`, `{"text":1}`} {
		if err := json.Unmarshal([]byte(bad), &p); err == nil {
			t.Errorf("%s decoded as a part", bad)
		}
	}
	a := Artifact{Parts: []Part{TextPart("a"), FilePart("f", "", []byte{1}), TextPart(""), TextPart("b")}}
	if got := a.Text(); got != "a\nb" {
		t.Errorf("Artifact.Text = %q", got)
	}
}

func TestTaskHelpersFillIDs(t *testing.T) {
	t.Parallel()
	task := &Task{ID: "t", ContextID: "c"}
	task.Append(Message{Role: RoleAgent, Parts: []Part{TextPart("x")}})
	m := task.History[0]
	if m.MessageID == "" || m.TaskID != "t" || m.ContextID != "c" {
		t.Errorf("appended message = %+v", m)
	}

	task.AppendArtifact("new", []Part{TextPart("p1")}, false)
	task.AppendArtifact("new", []Part{TextPart("p2")}, true)
	if len(task.Artifacts) != 1 || task.Artifacts[0].ArtifactID != "new" || task.Artifacts[0].Text() != "p1\np2" {
		t.Errorf("artifacts = %+v", task.Artifacts)
	}
}

// newEntry returns a task entry in the working state.
func newEntry() *taskEntry {
	return &taskEntry{
		task: &Task{ID: "t", ContextID: "c", Status: TaskStatus{State: TaskStateWorking}},
		subs: map[*subscriber]struct{}{},
	}
}

func TestBroadcastEndsLaggingStreams(t *testing.T) {
	t.Parallel()
	e := newEntry()
	e.mu.Lock()
	fast := e.subscribeLocked(false)
	<-fast.ch // drain the snapshot
	slow := &subscriber{ch: make(chan []byte, 1)}
	slow.ch <- []byte("unread")
	e.subs[slow] = struct{}{}

	ev := StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: "t", Status: TaskStatus{State: TaskStateCompleted}}}
	e.broadcastLocked(ev)
	_, slowKept := e.subs[slow]
	_, fastKept := e.subs[fast]
	e.mu.Unlock()

	if slowKept || !fastKept {
		t.Fatalf("slow kept %v, fast kept %v; want only the fast stream kept", slowKept, fastKept)
	}
	if b := <-fast.ch; !strings.Contains(string(b), "TASK_STATE_COMPLETED") {
		t.Errorf("fast stream got %s", b)
	}
	<-slow.ch
	if _, open := <-slow.ch; open {
		t.Error("the lagging stream was not closed")
	}
}

func TestBroadcastSkipsUnencodableEvent(t *testing.T) {
	t.Parallel()
	e := newEntry()
	e.mu.Lock()
	sub := e.subscribeLocked(false)
	<-sub.ch
	e.broadcastLocked(StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{Metadata: map[string]any{"f": func() {}}}})
	_, kept := e.subs[sub]
	e.mu.Unlock()
	if !kept {
		t.Error("the stream was ended")
	}
	select {
	case b := <-sub.ch:
		t.Errorf("stream got %s, want nothing", b)
	default:
	}
}

func TestCloseSubsUntilIdleOnly(t *testing.T) {
	t.Parallel()
	e := newEntry()
	e.mu.Lock()
	turn := e.subscribeLocked(true)
	watcher := e.subscribeLocked(false)
	e.closeSubsLocked(true)
	_, turnKept := e.subs[turn]
	_, watcherKept := e.subs[watcher]
	e.mu.Unlock()
	if turnKept || !watcherKept {
		t.Errorf("turn kept %v, watcher kept %v; want only the watcher kept", turnKept, watcherKept)
	}
	e.unsubscribe(watcher)
	e.unsubscribe(watcher) // a second call is a no-op
	e.mu.Lock()
	n := len(e.subs)
	e.mu.Unlock()
	if n != 0 {
		t.Errorf("subscribers left = %d", n)
	}
}

// failingWriter is a ResponseWriter whose body writes fail, as when the
// client has gone away.
type failingWriter struct{ h http.Header }

func (w *failingWriter) Header() http.Header       { return w.h }
func (w *failingWriter) WriteHeader(int)           {}
func (w *failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// waitingServer returns a streaming server holding one task that waits
// for input.
func waitingServer(t *testing.T) (*Server, *taskEntry) {
	t.Helper()
	s := NewServer(AgentCard{Name: "n", Capabilities: AgentCapabilities{Streaming: true}}, nil)
	t.Cleanup(func() { _ = s.Close() })
	e := newEntry()
	e.task.Status.State = TaskStateInputRequired
	s.mu.Lock()
	s.tasks["t"] = e
	s.mu.Unlock()
	return s, e
}

func subscribeRequest(ctx context.Context) *http.Request {
	body := `{"jsonrpc":"2.0","id":1,"method":"SubscribeToTask","params":{"id":"t"}}`
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set(HeaderVersion, ProtocolVersion)
	return r
}

func subsOf(e *taskEntry) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.subs)
}

func TestPumpUnsubscribesOnWriteError(t *testing.T) {
	t.Parallel()
	s, e := waitingServer(t)
	s.ServeHTTP(&failingWriter{h: http.Header{}}, subscribeRequest(context.Background()))
	if n := subsOf(e); n != 0 {
		t.Errorf("subscribers after a failed write = %d, want 0", n)
	}
}

// signalWriter is a ResponseWriter that records the body and closes
// wrote after the first body write.
type signalWriter struct {
	h     http.Header
	mu    sync.Mutex
	body  strings.Builder
	once  sync.Once
	wrote chan struct{}
}

func (w *signalWriter) Header() http.Header { return w.h }
func (w *signalWriter) WriteHeader(int)     {}
func (w *signalWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.body.Write(b)
	w.once.Do(func() { close(w.wrote) })
	return len(b), nil
}

func TestPumpUnsubscribesWhenClientLeaves(t *testing.T) {
	t.Parallel()
	s, e := waitingServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &signalWriter{h: http.Header{}, wrote: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeHTTP(w, subscribeRequest(ctx))
	}()
	select {
	case <-w.wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream sent nothing")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end when the client left")
	}
	if n := subsOf(e); n != 0 {
		t.Errorf("subscribers after the client left = %d, want 0", n)
	}
	w.mu.Lock()
	body := w.body.String()
	w.mu.Unlock()
	if !strings.HasPrefix(body, "data: ") || !strings.Contains(body, `"task"`) {
		t.Errorf("stream body = %q, want the task snapshot first", body)
	}
}

func TestStoreFullOfActiveTasks(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	s := NewServer(AgentCard{Name: "n"}, HandlerFunc(func(ctx context.Context, _ *Task) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}))
	t.Cleanup(func() { _ = s.Close() })
	s.maxTasks = 1

	args := func() *sendArgs {
		return &sendArgs{msg: UserText("x"), cfg: &SendMessageConfiguration{ReturnImmediately: true}}
	}
	if _, f := s.send(context.Background(), args()); f != nil {
		t.Fatalf("first send: %+v", f)
	}
	_, f := s.send(context.Background(), args())
	if f == nil || f.code != ErrCodeInternalError || f.message != "Task store is full" {
		t.Errorf("send to a full store = %+v", f)
	}
	close(release)
}

func TestStartAfterClose(t *testing.T) {
	t.Parallel()
	s := NewServer(AgentCard{Name: "n"}, nil)
	a := &sendArgs{msg: UserText("x")}
	e, created, f := s.begin(a)
	if f != nil {
		t.Fatal(f)
	}
	_ = s.Close()
	_, _, _, _, f = s.start(e, a, created, context.Background(), false)
	if f == nil || f.code != ErrCodeInternalError {
		t.Errorf("start after Close = %+v, want an internal error", f)
	}
	if got := e.snapshot().Status.State; got != TaskStateSubmitted {
		t.Errorf("state = %s, want the task left submitted", got)
	}
}
