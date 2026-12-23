package observability

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestConvertSpan_StatusAndEvents(t *testing.T) {
	t.Parallel()
	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}})
	start := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct {
		name string
		code codes.Code
		desc string
		want string
	}{
		{"unset", codes.Unset, "", "unset"},
		{"ok", codes.Ok, "", "ok"},
		{"error", codes.Error, "upstream failed", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stub := tracetest.SpanStub{
				Name: "chat m",
				SpanContext: trace.NewSpanContext(trace.SpanContextConfig{
					TraceID: traceID, SpanID: trace.SpanID{2},
				}),
				Parent:    parent,
				StartTime: start,
				EndTime:   start.Add(time.Second),
				Status:    sdktrace.Status{Code: tc.code, Description: tc.desc},
				Attributes: []attribute.KeyValue{
					attribute.String(AttrGaldorRunID, "run-7"),
					attribute.Int(AttrGenAIUsageInputTokens, 12),
				},
				Events: []sdktrace.Event{{
					Name: "exception",
					Time: start.Add(time.Millisecond),
					Attributes: []attribute.KeyValue{
						attribute.String("exception.message", "boom"),
						{Key: "dropped"}, // an invalid value is left out
					},
				}},
			}
			got := convertSpan(stub.Snapshot())
			if got.StatusCode != tc.want || got.StatusMessage != tc.desc {
				t.Errorf("status = %q %q, want %q %q", got.StatusCode, got.StatusMessage, tc.want, tc.desc)
			}
			if got.SpanID != (trace.SpanID{2}).String() || got.TraceID != traceID.String() ||
				got.ParentSpanID != (trace.SpanID{1}).String() {
				t.Errorf("ids = %s %s %s", got.SpanID, got.TraceID, got.ParentSpanID)
			}
			if got.RunID != "run-7" {
				t.Errorf("run id = %q", got.RunID)
			}
			if got.StartTimeUnixNano != start.UnixNano() || got.EndTimeUnixNano != start.Add(time.Second).UnixNano() {
				t.Errorf("times = %d..%d", got.StartTimeUnixNano, got.EndTimeUnixNano)
			}
			if got.Attributes[AttrGenAIUsageInputTokens] != int64(12) {
				t.Errorf("attributes = %+v", got.Attributes)
			}
			if len(got.Events) != 1 {
				t.Fatalf("events = %+v", got.Events)
			}
			ev := got.Events[0]
			if ev.Name != "exception" || ev.TimeUnixNano != start.Add(time.Millisecond).UnixNano() {
				t.Errorf("event = %+v", ev)
			}
			if !reflect.DeepEqual(ev.Attributes, map[string]any{"exception.message": "boom"}) {
				t.Errorf("event attributes = %+v", ev.Attributes)
			}
		})
	}
}

// TestSQLiteExporter_PersistsErrorEvents checks that an error recorded on
// a span reaches the store with its status and exception event.
func TestSQLiteExporter_PersistsErrorEvents(t *testing.T) {
	t.Parallel()
	exp := newSQLiteExporter(t)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	_, span := tp.Tracer("test").Start(context.Background(), "execute_tool add",
		trace.WithAttributes(attribute.String(AttrGaldorRunID, "run-err")))
	recordSpanError(span, os.ErrPermission, "_OTHER")
	span.End()

	spans, err := exp.Store().SpansForRun(context.Background(), "run-err")
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	got := spans[0]
	if got.StatusCode != "error" || got.StatusMessage != os.ErrPermission.Error() {
		t.Errorf("status = %q %q", got.StatusCode, got.StatusMessage)
	}
	if got.Attributes[AttrErrorType] != "_OTHER" {
		t.Errorf("error.type = %v", got.Attributes[AttrErrorType])
	}
	if len(got.Events) != 1 || got.Events[0].Name != "exception" ||
		got.Events[0].Attributes["exception.message"] != os.ErrPermission.Error() {
		t.Errorf("events = %+v", got.Events)
	}
}

func TestAttrValueToGo_AllSliceTypes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   attribute.Value
		want any
	}{
		{attribute.StringSliceValue([]string{"a"}), []string{"a"}},
		{attribute.BoolSliceValue([]bool{true, false}), []bool{true, false}},
		{attribute.Int64SliceValue([]int64{1, 2}), []int64{1, 2}},
		{attribute.Float64SliceValue([]float64{0.5}), []float64{0.5}},
	} {
		got, ok := attrValueToGo(tc.in)
		if !ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("attrValueToGo(%v) = %#v, %v; want %#v", tc.in.Type(), got, ok, tc.want)
		}
	}
}

func TestNewSQLiteExporter_NegativeIntervalUsesDefault(t *testing.T) {
	t.Parallel()
	exp, err := NewSQLiteExporter(filepath.Join(t.TempDir(), "spans.db"), WithCheckpointInterval(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exp.Shutdown(context.Background()) })
	if exp.checkpointInterval != DefaultCheckpointInterval {
		t.Errorf("interval = %v, want %v", exp.checkpointInterval, DefaultCheckpointInterval)
	}
	if exp.ckptDone == nil {
		t.Error("checkpoint goroutine not started")
	}
}

func TestNewSQLiteExporter_ParentIsAFile(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := NewSQLiteExporter(filepath.Join(file, "sub", "spans.db"))
	if err == nil || !strings.Contains(err.Error(), "create span store dir") {
		t.Errorf("err = %v, want a create span store dir error", err)
	}
}

// syncBuffer is a bytes.Buffer safe for the checkpoint goroutine to write
// while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestSQLiteExporter_CheckpointFailureIsLogged checks that a failing
// background checkpoint is reported on the configured logger. The failure
// is induced by closing the underlying store out from under the exporter.
func TestSQLiteExporter_CheckpointFailureIsLogged(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	exp, err := NewSQLiteExporter(filepath.Join(t.TempDir(), "spans.db"),
		WithCheckpointInterval(5*time.Millisecond), WithCheckpointLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exp.Shutdown(context.Background()) })
	if err := exp.Store().Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "wal_checkpoint failed") {
		if time.Now().After(deadline) {
			t.Fatalf("no checkpoint failure logged; logs = %q", logs.String())
		}
		time.Sleep(time.Millisecond)
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "err=") {
		t.Errorf("log line = %q, want a warning carrying the error", out)
	}
}
