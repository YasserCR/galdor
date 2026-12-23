package ui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/YasserCR/galdor/internal/store"
)

type sseEvent struct {
	name string
	data string
}

// startStream opens the SSE feed of srv over a real HTTP connection and
// returns a channel of parsed events, closed when the stream ends.
func startStream(t *testing.T, srv *Server, query string) <-chan sseEvent {
	t.Helper()
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/stream/runs?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // closed in t.Cleanup below
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", resp.StatusCode)
	}
	events := make(chan sseEvent, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		var cur sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				cur.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				cur.data = strings.TrimPrefix(line, "data: ")
			case line == "":
				select {
				case events <- cur:
				case <-ctx.Done():
					return
				}
				cur = sseEvent{}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
		<-done
	})
	return events
}

// next returns the next event, failing the test if the stream ends first.
func next(t *testing.T, events <-chan sseEvent) sseEvent {
	t.Helper()
	ev, ok := <-events
	if !ok {
		t.Fatal("stream ended unexpectedly")
	}
	return ev
}

// TestStreamRuns_EmitsOnlyTouchedRunsAndDedupsUnchangedEnds checks that a
// pre-existing run is never replayed, that a new span which leaves a run's
// end time unchanged does not re-emit it, and that a later end does.
func TestStreamRuns_EmitsOnlyTouchedRunsAndDedupsUnchangedEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "traces.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if insErr := s.InsertSpans(ctx, []store.Span{
		{SpanID: "old", TraceID: "t-old", Name: "galdor.graph.run", RunID: "run-old", StartTimeUnixNano: 10, EndTimeUnixNano: 20},
	}); insErr != nil {
		t.Fatal(insErr)
	}
	srv, err := NewServer(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	events := startStream(t, srv, "interval=100ms&_max-iterations=150")

	var runs []store.RunSummary
	// waitRun reads until a run event arrives, recording every run event.
	waitRun := func() store.RunSummary {
		t.Helper()
		for {
			ev := next(t, events)
			if ev.name == "error" {
				t.Fatalf("unexpected error event: %s", ev.data)
			}
			if ev.name != "run" {
				continue
			}
			var r store.RunSummary
			if err := json.Unmarshal([]byte(ev.data), &r); err != nil {
				t.Fatalf("run payload %q: %v", ev.data, err)
			}
			runs = append(runs, r)
			return r
		}
	}
	// waitTickAfter blocks until a full poll has started after `after`:
	// the first heartbeat stamped later than `after` ends a tick that may
	// have polled before it, so the heartbeat following it is the one
	// that proves a later poll ran.
	waitTickAfter := func(after int64) {
		t.Helper()
		seenLater := false
		for {
			ev := next(t, events)
			switch ev.name {
			case "run":
				var r store.RunSummary
				if err := json.Unmarshal([]byte(ev.data), &r); err != nil {
					t.Fatal(err)
				}
				runs = append(runs, r)
			case "heartbeat":
				ts, err := strconv.ParseInt(ev.data, 10, 64)
				if err != nil {
					t.Fatalf("heartbeat payload %q: %v", ev.data, err)
				}
				if seenLater {
					return
				}
				seenLater = ts > after
			}
		}
	}
	insert := func(sp store.Span) int64 {
		t.Helper()
		if err := s.InsertSpans(ctx, []store.Span{sp}); err != nil {
			t.Fatal(err)
		}
		return time.Now().UnixNano()
	}

	if ev := next(t, events); ev.name != "heartbeat" {
		t.Fatalf("first event = %q, want heartbeat", ev.name)
	}
	insert(store.Span{SpanID: "a1", TraceID: "t-a", Name: "galdor.graph.run", RunID: "run-a", StartTimeUnixNano: 1000, EndTimeUnixNano: 2000})
	if r := waitRun(); r.RunID != "run-a" || r.EndTimeUnixNano != 2000 {
		t.Fatalf("first run event = %+v, want run-a ending at 2000", r)
	}

	// A child inside the run's window: the run's end time is unchanged.
	waitTickAfter(insert(store.Span{SpanID: "a2", TraceID: "t-a", ParentSpanID: "a1", Name: "chat", StartTimeUnixNano: 1100, EndTimeUnixNano: 1500}))

	// A span ending later moves the run's end: it must be re-emitted.
	insert(store.Span{SpanID: "a3", TraceID: "t-a", ParentSpanID: "a1", Name: "chat", StartTimeUnixNano: 1200, EndTimeUnixNano: 3000})
	if r := waitRun(); r.RunID != "run-a" || r.EndTimeUnixNano != 3000 {
		t.Fatalf("run event after the later span = %+v, want run-a ending at 3000", r)
	}

	if len(runs) != 2 {
		t.Fatalf("run events = %+v, want exactly two (no replay of run-old, no duplicate for an unchanged end)", runs)
	}
	if runs[0].SpanCount != 1 || runs[1].SpanCount != 3 {
		t.Errorf("span counts = %d, %d; want 1, 3", runs[0].SpanCount, runs[1].SpanCount)
	}
}

// A store read failure mid-stream is reported as an SSE error event and
// ends the stream.
func TestStreamRuns_StoreErrorEndsStreamWithErrorEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "traces.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	srv, err := NewServer(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	events := startStream(t, srv, "interval=100ms&_max-iterations=150")
	if ev := next(t, events); ev.name != "heartbeat" {
		t.Fatalf("first event = %q, want heartbeat", ev.name)
	}
	// A row whose attributes column is not JSON makes the next poll fail.
	if _, err := s.DB().ExecContext(ctx, `
		INSERT INTO spans (span_id, trace_id, name, start_time_unix_nano, end_time_unix_nano, attrs_json, run_id)
		VALUES ('bad', 't', 'n', 1, 2, '{broken', 'r')`); err != nil {
		t.Fatal(err)
	}
	var errEvent *sseEvent
	for ev := range events {
		if ev.name == "error" {
			errEvent = &ev
			continue
		}
		if errEvent != nil {
			t.Errorf("event %q after the error event; the stream must end", ev.name)
		}
	}
	if errEvent == nil {
		t.Fatal("stream ended without an error event")
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(errEvent.data), &payload); err != nil {
		t.Fatalf("error payload %q: %v", errEvent.data, err)
	}
	if !strings.Contains(payload["error"], "decode attrs for span bad") {
		t.Errorf("error payload = %q, want the decode failure", payload["error"])
	}
}

// noFlushWriter is a ResponseWriter that cannot stream.
type noFlushWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *noFlushWriter) Header() http.Header         { return w.header }
func (w *noFlushWriter) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *noFlushWriter) WriteHeader(code int)        { w.code = code }

func TestStreamRuns_RequiresFlusher(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t)
	w := &noFlushWriter{header: http.Header{}}
	srv.ServeHTTP(w, loopbackReq(http.MethodGet, "/api/stream/runs", nil))
	if w.code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.code)
	}
	if !strings.Contains(w.body.String(), "streaming not supported") {
		t.Errorf("body = %q", w.body.String())
	}
	if ct := w.header.Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q; an unstreamable response must not advertise SSE", ct)
	}
}

func TestWriteSSE_Framing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		payload any
		want    string
	}{
		{[]byte(`{"a":1}`), "event: e\ndata: {\"a\":1}\n\n"},
		{"plain text", "event: e\ndata: plain text\n\n"},
		{store.RunSummary{RunID: "r", SpanCount: 2}, "event: e\ndata: " + mustJSON(t, store.RunSummary{RunID: "r", SpanCount: 2}) + "\n\n"},
		{int64(42), "event: e\ndata: 42\n\n"},
		{map[string]string{"error": "x"}, "event: e\ndata: {\"error\":\"x\"}\n\n"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		writeSSE(rec, rec, "e", c.payload)
		if got := rec.Body.String(); got != c.want {
			t.Errorf("writeSSE(%#v) = %q, want %q", c.payload, got, c.want)
		}
		if !rec.Flushed {
			t.Errorf("writeSSE(%#v) did not flush", c.payload)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseMaxIters(t *testing.T) {
	t.Parallel()
	cases := map[string]int{"": 0, "3": 3, "abc": 0}
	for in, want := range cases {
		if got := parseMaxIters(in); got != want {
			t.Errorf("parseMaxIters(%q) = %d, want %d", in, got, want)
		}
	}
}
