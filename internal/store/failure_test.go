package store

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestClosedStore_MethodsReturnErrors verifies every query path reports
// a closed database as an error (wrapped with its operation name where the
// method adds one) instead of returning empty results.
func TestClosedStore_MethodsReturnErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, openErr := Open(ctx, filepath.Join(t.TempDir(), "traces.db"))
	if openErr != nil {
		t.Fatal(openErr)
	}
	if closeErr := s.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	cases := []struct {
		name string
		call func() error
		want string // substring of the error; "" means any error
	}{
		{"OverallStats", func() error { _, err := s.OverallStats(ctx); return err }, "store: overall stats"},
		{"StatsByProvider", func() error { _, err := s.StatsByProvider(ctx); return err }, "store: grouped stats"},
		{"StatsByModel", func() error { _, err := s.StatsByModel(ctx); return err }, "store: grouped stats"},
		{"MaxSpanRowid", func() error { _, err := s.MaxSpanRowid(ctx); return err }, ""},
		{"SpanCount", func() error { _, err := s.SpanCount(ctx); return err }, ""},
		{"InsertSpans", func() error {
			return s.InsertSpans(ctx, []Span{{SpanID: "a", TraceID: "t", Name: "n"}})
		}, "store: begin tx"},
		{"ListRuns", func() error { _, err := s.ListRuns(ctx, 10); return err }, "store: list runs"},
		{"SetGraphSpec", func() error { return s.SetGraphSpec(ctx, "r", []byte(`{}`)) }, "store: set graph spec"},
		{"GetGraphSpec", func() error { _, err := s.GetGraphSpec(ctx, "r"); return err }, "store: get graph spec"},
		{"OrphanSpanCount", func() error { _, err := s.OrphanSpanCount(ctx); return err }, "store: orphan span count"},
		{"SpansForRun", func() error { _, err := s.SpansForRun(ctx, "r"); return err }, "store: spans for run"},
		{"Checkpoint", func() error { return s.Checkpoint(ctx, "PASSIVE") }, "store: wal_checkpoint(PASSIVE)"},
	}
	for _, c := range cases {
		callErr := c.call()
		if callErr == nil {
			t.Errorf("%s on a closed store returned nil error", c.name)
			continue
		}
		if c.want != "" && !strings.Contains(callErr.Error(), c.want) {
			t.Errorf("%s error = %v, want it to contain %q", c.name, callErr, c.want)
		}
	}

	spans, cursor, err := s.SpansSince(ctx, 7, 10)
	if err == nil || !strings.Contains(err.Error(), "store: spans since") {
		t.Errorf("SpansSince error = %v, want a wrapped spans-since error", err)
	}
	if cursor != 7 || spans != nil {
		t.Errorf("SpansSince on error = (%v, %d), want (nil, 7): the cursor must not move", spans, cursor)
	}
}

// insertRaw writes a spans row directly, bypassing InsertSpans, so tests
// can plant rows an older or buggy writer might have left behind.
func insertRaw(t *testing.T, s *Store, spanID, runID string, start any, attrs, events string) {
	t.Helper()
	_, err := s.DB().ExecContext(context.Background(), `
		INSERT INTO spans (span_id, trace_id, name, start_time_unix_nano,
		                   end_time_unix_nano, attrs_json, events_json, run_id)
		VALUES (?, 'trace', 'n', ?, 10, ?, ?, ?)`,
		spanID, start, attrs, events, runID)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCorruptJSONColumns_SurfaceDecodeErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		attrs  string
		events string
		want   string
	}{
		{"attrs", `{not json`, `[]`, "store: decode attrs for span bad"},
		{"events", `{}`, `[oops`, "store: decode events for span bad"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := openTempStore(t)
			ctx := context.Background()
			insertRaw(t, s, "bad", "run", int64(1), c.attrs, c.events)

			if _, err := s.SpansForRun(ctx, "run"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("SpansForRun error = %v, want %q", err, c.want)
			}
			spans, cursor, err := s.SpansSince(ctx, 0, 10)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("SpansSince error = %v, want %q", err, c.want)
			}
			if spans != nil || cursor != 0 {
				t.Errorf("SpansSince on error = (%v, %d), want (nil, 0)", spans, cursor)
			}
		})
	}
}

// A non-integer timestamp (a row no galdor writer produces) must surface
// as a scan error on every read path rather than be silently coerced.
func TestNonIntegerTimestamp_SurfacesScanErrors(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	insertRaw(t, s, "bad", "run", 1.5, `{"gen_ai.operation.name":"chat","gen_ai.provider.name":"p"}`, `[]`)

	cases := []struct {
		name string
		call func() error
	}{
		{"SpansForRun", func() error { _, err := s.SpansForRun(ctx, "run"); return err }},
		{"SpansSince", func() error { _, _, err := s.SpansSince(ctx, 0, 10); return err }},
		{"ListRuns", func() error { _, err := s.ListRuns(ctx, 10); return err }},
		{"OverallStats", func() error { _, err := s.OverallStats(ctx); return err }},
		{"StatsByProvider", func() error { _, err := s.StatsByProvider(ctx); return err }},
	}
	for _, c := range cases {
		if err := c.call(); err == nil {
			t.Errorf("%s returned nil error for a non-integer timestamp", c.name)
		}
	}
}

func TestInsertSpans_FailedRowRollsBackWholeBatch(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	if _, err := s.DB().ExecContext(ctx, `
		CREATE TRIGGER reject_bad BEFORE INSERT ON spans
		WHEN NEW.span_id = 'bad'
		BEGIN SELECT RAISE(ABORT, 'rejected by test trigger'); END`); err != nil {
		t.Fatal(err)
	}
	err := s.InsertSpans(ctx, []Span{
		{SpanID: "good", TraceID: "t", Name: "n", StartTimeUnixNano: 1, EndTimeUnixNano: 2},
		{SpanID: "bad", TraceID: "t", Name: "n", StartTimeUnixNano: 1, EndTimeUnixNano: 2},
	})
	if err == nil || !strings.Contains(err.Error(), "store: insert span bad") {
		t.Fatalf("InsertSpans error = %v, want an insert failure naming span bad", err)
	}
	if n, err := s.SpanCount(ctx); err != nil || n != 0 {
		t.Fatalf("SpanCount = %d, %v; want 0 (the batch must roll back)", n, err)
	}
}

func TestInsertSpans_PrepareFailure(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	if _, err := s.DB().ExecContext(ctx, `DROP TABLE spans`); err != nil {
		t.Fatal(err)
	}
	err := s.InsertSpans(ctx, []Span{{SpanID: "a", TraceID: "t", Name: "n"}})
	if err == nil || !strings.Contains(err.Error(), "store: prepare") {
		t.Fatalf("InsertSpans error = %v, want a prepare failure", err)
	}
}

func TestInsertSpans_UnencodableValuesRejected(t *testing.T) {
	t.Parallel()
	good := Span{SpanID: "good", TraceID: "t", Name: "n", StartTimeUnixNano: 1, EndTimeUnixNano: 2}
	cases := []struct {
		name string
		bad  Span
		want string
	}{
		{
			name: "attributes",
			bad:  Span{SpanID: "bad", TraceID: "t", Name: "n", Attributes: map[string]any{"x": math.NaN()}},
			want: "store: marshal attrs",
		},
		{
			name: "events",
			bad: Span{SpanID: "bad", TraceID: "t", Name: "n", Events: []Event{
				{Name: "e", Attributes: map[string]any{"x": math.Inf(1)}},
			}},
			want: "store: marshal events",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := openTempStore(t)
			ctx := context.Background()
			err := s.InsertSpans(ctx, []Span{good, c.bad})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("InsertSpans error = %v, want %q", err, c.want)
			}
			if n, err := s.SpanCount(ctx); err != nil || n != 0 {
				t.Fatalf("SpanCount = %d, %v; want 0 (the batch must roll back)", n, err)
			}
		})
	}
}

func TestInsertSpans_EventsRoundTrip(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	events := []Event{
		{Name: "exception", TimeUnixNano: 15, Attributes: map[string]any{"exception.message": "boom"}},
		{Name: "retry", TimeUnixNano: 16},
	}
	if err := s.InsertSpans(ctx, []Span{{
		SpanID: "s", TraceID: "t", Name: "n", StartTimeUnixNano: 10, EndTimeUnixNano: 20,
		StatusCode: "ERROR", StatusMessage: "boom", RunID: "r", Events: events,
	}}); err != nil {
		t.Fatal(err)
	}

	byRun, err := s.SpansForRun(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	since, cursor, err := s.SpansSince(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if cursor != 1 {
		t.Errorf("SpansSince cursor = %d, want 1", cursor)
	}
	for name, got := range map[string][]Span{"SpansForRun": byRun, "SpansSince": since} {
		if len(got) != 1 {
			t.Fatalf("%s returned %d spans, want 1", name, len(got))
		}
		if !reflect.DeepEqual(got[0].Events, events) {
			t.Errorf("%s events = %+v, want %+v", name, got[0].Events, events)
		}
		if got[0].StatusCode != "error" || got[0].StatusMessage != "boom" {
			t.Errorf("%s status = %q/%q, want normalized error/boom", name, got[0].StatusCode, got[0].StatusMessage)
		}
	}
}

func TestSetGraphSpec_EmptySpecRejected(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	for _, spec := range [][]byte{nil, {}} {
		if err := s.SetGraphSpec(ctx, "run", spec); err == nil {
			t.Errorf("SetGraphSpec(%q) = nil, want error", spec)
		}
	}
	if got, err := s.GetGraphSpec(ctx, "run"); err != nil || got != "" {
		t.Errorf("GetGraphSpec after rejected set = %q, %v; want empty", got, err)
	}
}

func TestOrphanSpanCount(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	if n, err := s.OrphanSpanCount(ctx); err != nil || n != 0 {
		t.Fatalf("empty store orphans = %d, %v; want 0", n, err)
	}
	if err := s.InsertSpans(ctx, []Span{
		// A run trace: the child without run_id still belongs to a run.
		{SpanID: "root", TraceID: "with-run", Name: "run", RunID: "r1", StartTimeUnixNano: 1, EndTimeUnixNano: 9},
		{SpanID: "child", TraceID: "with-run", ParentSpanID: "root", Name: "chat", StartTimeUnixNano: 2, EndTimeUnixNano: 3},
		// A trace no span of which carries a run id: both are orphans.
		{SpanID: "o1", TraceID: "orphan", Name: "raw", StartTimeUnixNano: 1, EndTimeUnixNano: 2},
		{SpanID: "o2", TraceID: "orphan", ParentSpanID: "o1", Name: "raw", StartTimeUnixNano: 1, EndTimeUnixNano: 2},
	}); err != nil {
		t.Fatal(err)
	}
	n, err := s.OrphanSpanCount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("OrphanSpanCount = %d, want 2", n)
	}
}

// fakeRows feeds foldStats a scripted row set.
type fakeRows struct {
	n       int
	scanErr error
	err     error
}

func (f *fakeRows) Next() bool {
	if f.n == 0 {
		return false
	}
	f.n--
	return true
}

func (f *fakeRows) Scan(dest ...any) error {
	if f.scanErr != nil {
		return f.scanErr
	}
	*dest[0].(*string) = "chat m"
	*dest[1].(*string) = `{"gen_ai.usage.input_tokens":3}`
	*dest[2].(*string) = "ok"
	*dest[3].(*int64) = 5
	return nil
}

func (f *fakeRows) Err() error { return f.err }

func TestFoldStats(t *testing.T) {
	t.Parallel()
	errScan := errors.New("scan failed")
	errIter := errors.New("iteration failed")

	if _, err := foldStats(&fakeRows{n: 1, scanErr: errScan}, "k"); !errors.Is(err, errScan) {
		t.Errorf("scan error = %v, want %v", err, errScan)
	}
	if _, err := foldStats(&fakeRows{n: 2, err: errIter}, "k"); !errors.Is(err, errIter) {
		t.Errorf("iteration error = %v, want %v", err, errIter)
	}
	got, err := foldStats(&fakeRows{n: 2}, "k")
	if err != nil {
		t.Fatal(err)
	}
	want := Stats{Key: "k", SpanCount: 2, InputTokens: 6, LatencyP50Ns: 5, LatencyP95Ns: 5, LatencyP99Ns: 5, LatencyMaxNs: 5}
	if got != want {
		t.Errorf("foldStats = %+v, want %+v", got, want)
	}
}
