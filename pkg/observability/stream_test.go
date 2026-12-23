package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// failingStream returns its events, then err.
type failingStream struct {
	scriptedStream
	err error
}

func (f *failingStream) Recv(ctx context.Context) (provider.Event, error) {
	ev, err := f.scriptedStream.Recv(ctx)
	if errors.Is(err, io.EOF) {
		return provider.Event{}, f.err
	}
	return ev, err
}

// drain reads r until it returns an error, and returns that error.
func drain(t *testing.T, r provider.StreamReader) error {
	t.Helper()
	for range 1000 {
		if _, err := r.Recv(context.Background()); err != nil {
			return err
		}
	}
	t.Fatal("stream never ended")
	return nil
}

// waitForSpans polls exp until it holds n spans, failing after a
// generous deadline.
func waitForSpans(t *testing.T, exp *tracetest.InMemoryExporter, n int) tracetest.SpanStubs {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		spans := exp.GetSpans()
		if len(spans) >= n {
			return spans
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d spans, want %d", len(spans), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestInstrumentProvider_StreamErrorEndsSpan(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	streamErr := fmt.Errorf("upstream: %w", provider.ErrServer)
	inner := &failingStream{
		scriptedStream: scriptedStream{events: []provider.Event{
			{Type: provider.EventMessageStart, Model: "m-1"},
			{Type: provider.EventContentDelta, ContentDelta: "par"},
		}},
		err: streamErr,
	}
	p := InstrumentProvider(fakeProvider{stream: inner}, tp.Tracer("test"), WithCaptureContent(true))
	r, err := p.Stream(context.Background(), provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if err := drain(t, r); !errors.Is(err, provider.ErrServer) {
		t.Fatalf("stream err = %v, want ErrServer", err)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Status.Code != codes.Error || span.Status.Description != streamErr.Error() {
		t.Errorf("status = %+v", span.Status)
	}
	a := attrMap(span.Attributes)
	if got := a[AttrErrorType].AsString(); got != "server_error" {
		t.Errorf("error.type = %q, want server_error", got)
	}
	// No terminal event arrived, so no usage or finish reason is recorded.
	if _, ok := a[AttrGenAIResponseFinish]; ok {
		t.Error("finish_reasons recorded for a stream that never stopped")
	}
	// What the caller received before the failure is still recorded.
	if got := a[AttrGenAIOutputMessages].AsString(); got != `[{"role":"assistant","parts":[{"type":"text","content":"par"}]}]` {
		t.Errorf("output.messages = %s", got)
	}
	if len(span.Events) == 0 || span.Events[0].Name != "exception" {
		t.Errorf("events = %+v, want the recorded exception", span.Events)
	}
}

// TestInstrumentProvider_StreamTerminalEventIdentity checks that the
// model and response ID on the terminal event override the ones from the
// start event.
func TestInstrumentProvider_StreamTerminalEventIdentity(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	p := InstrumentProvider(fakeProvider{stream: &scriptedStream{events: []provider.Event{
		{Type: provider.EventMessageStart, Model: "alias", ResponseID: "tmp"},
		{Type: provider.EventContentDelta, ContentDelta: "ok"},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonEndTurn, Model: "m-2026-01", ResponseID: "resp_9"},
	}}}, tp.Tracer("test"))
	r, err := p.Stream(context.Background(), provider.Request{Model: "alias"})
	if err != nil {
		t.Fatal(err)
	}
	if err := drain(t, r); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	if got := a[AttrGenAIResponseModel].AsString(); got != "m-2026-01" {
		t.Errorf("response.model = %q", got)
	}
	if got := a[AttrGenAIResponseID].AsString(); got != "resp_9" {
		t.Errorf("response.id = %q", got)
	}
	if got := a[AttrGenAIResponseFinish].AsStringSlice(); len(got) != 1 || got[0] != "stop" {
		t.Errorf("finish_reasons = %v", got)
	}
}

// TestInstrumentProvider_StreamToolDeltas covers tool-call assembly: a
// delta without an ID is ignored, the signature is kept, and a tool-call
// delta counts as the first chunk of output.
func TestInstrumentProvider_StreamToolDeltas(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	p := InstrumentProvider(fakeProvider{stream: &scriptedStream{events: []provider.Event{
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", Name: "lookup", ArgumentsDelta: `{"q":`}},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ArgumentsDelta: `"orphan"`}},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", ArgumentsDelta: `"go"}`, Signature: "sig-c1"}},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonToolUse},
	}}}, tp.Tracer("test"), WithCaptureContent(true), WithMeter(meter))
	r, err := p.Stream(context.Background(), provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if err := drain(t, r); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	want := `[{"role":"assistant","parts":[{"type":"tool_call","id":"c1","name":"lookup","arguments":{"q":"go"},"signature":"sig-c1"}]}]`
	if got := a[AttrGenAIOutputMessages].AsString(); got != want {
		t.Errorf("output.messages = %s, want %s", got, want)
	}
	if _, ok := a[AttrGenAIResponseTimeToFirstChunk]; !ok {
		t.Error("time_to_first_chunk missing for a stream that starts with a tool call")
	}
	h, ok := collect(t, reader)["gen_ai.client.inference.time_to_first_chunk"].(metricdata.Histogram[float64])
	if !ok || len(h.DataPoints) != 1 || h.DataPoints[0].Count != 1 {
		t.Fatalf("time_to_first_chunk metric = %+v", h)
	}
	if v, _ := h.DataPoints[0].Attributes.Value(AttrGenAIRequestModel); v.AsString() != "m" {
		t.Errorf("time_to_first_chunk request.model = %q", v.AsString())
	}
}

// TestInstrumentProvider_StreamPrefersTerminalMessage checks that the
// adapter's own assembly of the reply on the terminal event is what gets
// recorded, whether it holds text or only tool calls.
func TestInstrumentProvider_StreamPrefersTerminalMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop schema.Message
		want string
	}{
		{
			name: "text",
			stop: schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{schema.TextPart("assembled")}},
			want: `[{"role":"assistant","parts":[{"type":"text","content":"assembled"}]}]`,
		},
		{
			name: "tool calls only",
			stop: schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "t1", Name: "f", Arguments: []byte(`{}`)}}},
			want: `[{"role":"assistant","parts":[{"type":"tool_call","id":"t1","name":"f","arguments":{}}]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp, tp := newRecorder(t)
			stop := tc.stop
			p := InstrumentProvider(fakeProvider{stream: &scriptedStream{events: []provider.Event{
				{Type: provider.EventContentDelta, ContentDelta: "from deltas"},
				{Type: provider.EventMessageStop, StopReason: schema.StopReasonEndTurn, Message: &stop},
			}}}, tp.Tracer("test"), WithCaptureContent(true))
			r, err := p.Stream(context.Background(), provider.Request{Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			if err := drain(t, r); !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			if got := attrMap(exp.GetSpans()[0].Attributes)[AttrGenAIOutputMessages].AsString(); got != tc.want {
				t.Errorf("output.messages = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestInstrumentProvider_StreamAbandonedOnCancel checks that a stream the
// consumer walks away from still ends its span when the call's context
// is cancelled, recording the cancellation, and that a later Close does
// not end it twice.
func TestInstrumentProvider_StreamAbandonedOnCancel(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	inner := &scriptedStream{events: []provider.Event{
		{Type: provider.EventContentDelta, ContentDelta: "a"},
		{Type: provider.EventContentDelta, ContentDelta: "b"},
	}}
	p := InstrumentProvider(fakeProvider{stream: inner}, tp.Tracer("test"), WithMeter(meter))
	ctx, cancel := context.WithCancel(context.Background())
	r, err := p.Stream(ctx, provider.Request{Model: "m"})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if _, err := r.Recv(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	if n := len(exp.GetSpans()); n != 0 {
		cancel()
		t.Fatalf("span ended before the stream was abandoned (%d spans)", n)
	}
	cancel()

	span := waitForSpans(t, exp, 1)[0]
	if span.Status.Code != codes.Error || span.Status.Description != context.Canceled.Error() {
		t.Errorf("status = %+v, want error %q", span.Status, context.Canceled)
	}
	if got := attrMap(span.Attributes)[AttrErrorType].AsString(); got != "canceled" {
		t.Errorf("error.type = %q, want canceled", got)
	}
	h, ok := collect(t, reader)["gen_ai.client.inference.duration"].(metricdata.Histogram[float64])
	if !ok || len(h.DataPoints) != 1 || h.DataPoints[0].Count != 1 {
		t.Fatalf("duration = %+v", h)
	}
	if v, _ := h.DataPoints[0].Attributes.Value(AttrErrorType); v.AsString() != "canceled" {
		t.Errorf("duration error.type = %q, want canceled", v.AsString())
	}

	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if !inner.closed {
		t.Error("Close did not reach the inner stream")
	}
	if n := len(exp.GetSpans()); n != 1 {
		t.Errorf("spans after Close = %d, want 1", n)
	}
}
