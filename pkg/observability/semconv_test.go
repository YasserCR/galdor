package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

type namedProvider struct {
	fakeProvider
	name string
}

func (n namedProvider) Name() string { return n.name }

func attrMap(attrs []attribute.KeyValue) map[string]attribute.Value {
	m := make(map[string]attribute.Value, len(attrs))
	for _, kv := range attrs {
		m[string(kv.Key)] = kv.Value
	}
	return m
}

func TestInstrumentProvider_SemconvAttributes(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	maxTokens, temp := 256, 0.2
	p := InstrumentProvider(namedProvider{name: "google", fakeProvider: fakeProvider{
		resp: &provider.Response{
			ID:         "resp-1",
			Message:    schema.AssistantMessage("hi"),
			StopReason: schema.StopReasonMaxTokens,
			Usage:      schema.Usage{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 40, CacheCreationTokens: 10, ReasoningTokens: 30},
			Model:      "gemini-3.8-flash-001",
		},
	}}, tp.Tracer("test"))
	_, err := p.Generate(context.Background(), provider.Request{
		Model:         "gemini-3.8-flash",
		MaxTokens:     &maxTokens,
		Temperature:   &temp,
		StopSequences: []string{"END"},
		Messages:      []schema.Message{schema.UserMessage("hi")},
	})
	if err != nil {
		t.Fatal(err)
	}
	span := exp.GetSpans()[0]
	if span.SpanKind != trace.SpanKindClient {
		t.Errorf("span kind = %v, want client", span.SpanKind)
	}
	if span.Name != "chat gemini-3.8-flash" {
		t.Errorf("span name = %q", span.Name)
	}
	a := attrMap(span.Attributes)
	for _, legacy := range []string{AttrGenAISystem, AttrGaldorProvider, AttrGenAIPrompt, AttrGenAICompletion} {
		if _, ok := a[legacy]; ok {
			t.Errorf("legacy attribute %s still recorded", legacy)
		}
	}
	checks := map[string]any{
		AttrGenAIOperationName:              "chat",
		AttrGenAIProviderName:               "gcp.gemini",
		AttrGenAIOutputType:                 "text",
		AttrGenAIResponseID:                 "resp-1",
		AttrGenAIRequestMaxTokens:           int64(256),
		AttrGenAIRequestTemperature:         0.2,
		AttrGenAIResponseModel:              "gemini-3.8-flash-001",
		AttrGaldorStopReason:                "max_tokens",
		AttrGenAIUsageCacheReadInputTokens:  int64(40),
		AttrGenAIUsageCacheWriteInputTokens: int64(10),
		AttrGenAIUsageReasoningOutputTokens: int64(30),
	}
	for k, want := range checks {
		if got := a[k].AsInterface(); got != want {
			t.Errorf("%s = %v (%T), want %v", k, got, got, want)
		}
	}
	if got := a[AttrGenAIResponseFinish].AsStringSlice(); len(got) != 1 || got[0] != "length" {
		t.Errorf("finish_reasons = %v, want [length]", got)
	}
	if got := a[AttrGenAIRequestStopSequences].AsStringSlice(); len(got) != 1 || got[0] != "END" {
		t.Errorf("stop_sequences = %v", got)
	}
}

func TestInstrumentProvider_ErrorType(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	p := InstrumentProvider(fakeProvider{err: fmt.Errorf("wrapped: %w", provider.ErrRateLimited)}, tp.Tracer("test"))
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m"}); err == nil {
		t.Fatal("want error")
	}
	if got := attrMap(exp.GetSpans()[0].Attributes)[AttrErrorType].AsString(); got != "rate_limited" {
		t.Errorf("error.type = %q", got)
	}
}

func TestInstrumentProvider_SemconvContent(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	thinking := schema.ThinkingPart("let me think")
	p := InstrumentProvider(fakeProvider{resp: &provider.Response{
		Message: schema.Message{
			Role:      schema.RoleAssistant,
			Content:   []schema.ContentPart{thinking, schema.TextPart("Checking.")},
			ToolCalls: []schema.ToolCall{{ID: "c1", Name: "weather", Arguments: json.RawMessage(`{"city":"Lima"}`)}},
		},
		StopReason: schema.StopReasonToolUse,
	}}, tp.Tracer("test"), WithCaptureContent(true))
	_, err := p.Generate(context.Background(), provider.Request{
		Model: "m",
		Messages: []schema.Message{
			schema.SystemMessage("Be brief."),
			schema.UserMessage("Weather?"),
			schema.ToolResultMessage("c0", "earlier result"),
		},
		Tools: []schema.ToolDef{{Name: "weather", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)

	// System messages stay in the history, in place.
	want := `[{"role":"system","parts":[{"type":"text","content":"Be brief."}]},` +
		`{"role":"user","parts":[{"type":"text","content":"Weather?"}]},` +
		`{"role":"tool","parts":[{"type":"tool_call_response","id":"c0","response":"earlier result"}]}]`
	if got := a[AttrGenAIInputMessages].AsString(); got != want {
		t.Errorf("input.messages = %s", got)
	}
	// Reasoning stays out without WithCaptureReasoning.
	want = `[{"role":"assistant","parts":[{"type":"text","content":"Checking."},` +
		`{"type":"tool_call","id":"c1","name":"weather","arguments":{"city":"Lima"}}]}]`
	if got := a[AttrGenAIOutputMessages].AsString(); got != want {
		t.Errorf("output.messages = %s", got)
	}
	if got := a[AttrGenAIToolDefinitions].AsString(); got != `[{"type":"function","name":"weather","description":"d","parameters":{"type":"object"}}]` {
		t.Errorf("tool.definitions = %s", got)
	}
}

func TestInstrumentProvider_CaptureReasoning(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	thinking := schema.ContentPart{Type: schema.ContentTypeThinking, Text: "hmm", Signature: "sig"}
	p := InstrumentProvider(fakeProvider{resp: &provider.Response{
		Message: schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{thinking, schema.TextPart("ok")}},
	}}, tp.Tracer("test"), WithCaptureContent(true), WithCaptureReasoning(true))
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	want := `[{"role":"assistant","parts":[{"type":"reasoning","content":"hmm","signature":"sig"},{"type":"text","content":"ok"}]}]`
	if got := attrMap(exp.GetSpans()[0].Attributes)[AttrGenAIOutputMessages].AsString(); got != want {
		t.Errorf("output.messages = %s", got)
	}
}

func TestInstrumentProvider_StreamCapturesToolCalls(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	p := InstrumentProvider(fakeProvider{stream: &scriptedStream{events: []provider.Event{
		{Type: provider.EventMessageStart, Model: "m-1", ResponseID: "msg_1"},
		{Type: provider.EventContentDelta, ContentDelta: "Let me check."},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", Name: "weather", ArgumentsDelta: `{"city":`}},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", ArgumentsDelta: `"Lima"}`}},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonToolUse},
	}}}, tp.Tracer("test"), WithCaptureContent(true))
	r, err := p.Stream(context.Background(), provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := r.Recv(context.Background()); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	want := `[{"role":"assistant","parts":[{"type":"text","content":"Let me check."},` +
		`{"type":"tool_call","id":"c1","name":"weather","arguments":{"city":"Lima"}}]}]`
	if got := a[AttrGenAIOutputMessages].AsString(); got != want {
		t.Errorf("output.messages = %s", got)
	}
	if got := a[AttrGenAIResponseID].AsString(); got != "msg_1" {
		t.Errorf("response.id = %q", got)
	}
}

func TestInstrumentProvider_StreamTimeToFirstChunk(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	p := InstrumentProvider(fakeProvider{stream: &scriptedStream{events: []provider.Event{
		{Type: provider.EventMessageStart, Model: "m-1"},
		{Type: provider.EventContentDelta, ContentDelta: "Hi"},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonEndTurn, Usage: schema.Usage{InputTokens: 3, OutputTokens: 1}},
	}}}, tp.Tracer("test"))
	r, err := p.Stream(context.Background(), provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := r.Recv(context.Background()); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	if _, ok := a[AttrGenAIResponseTimeToFirstChunk]; !ok {
		t.Error("time_to_first_chunk missing")
	}
	if got := a[AttrGenAIResponseModel].AsString(); got != "m-1" {
		t.Errorf("response.model = %q", got)
	}
}

// collect returns the metrics recorded so far, by name.
func collect(t *testing.T, r *sdkmetric.ManualReader) map[string]metricdata.Aggregation {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]metricdata.Aggregation{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m.Data
		}
	}
	return out
}

func sumOf(t *testing.T, agg metricdata.Aggregation) int64 {
	t.Helper()
	s, ok := agg.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("aggregation %T is not an int64 sum", agg)
	}
	var total int64
	for _, dp := range s.DataPoints {
		total += dp.Value
	}
	return total
}

func TestInstrumentProvider_Metrics(t *testing.T) {
	t.Parallel()
	_, tp := newRecorder(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	p := InstrumentProvider(namedProvider{name: "bedrock", fakeProvider: fakeProvider{resp: &provider.Response{
		Message:    schema.AssistantMessage("hi"),
		StopReason: schema.StopReasonEndTurn,
		Usage:      schema.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 60, ReasoningTokens: 5},
		Model:      "claude",
	}}}, tp.Tracer("test"), WithMeter(meter))
	for range 2 {
		if _, err := p.Generate(context.Background(), provider.Request{Model: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	got := collect(t, reader)
	for name, want := range map[string]int64{
		"gen_ai.client.inference.usage.input_tokens":            200,
		"gen_ai.client.inference.usage.output_tokens":           40,
		"gen_ai.client.inference.usage.cache_read.input_tokens": 120,
		"gen_ai.client.inference.usage.reasoning.output_tokens": 10,
	} {
		if v := sumOf(t, got[name]); v != want {
			t.Errorf("%s = %d, want %d", name, v, want)
		}
	}
	h, ok := got["gen_ai.client.inference.duration"].(metricdata.Histogram[float64])
	if !ok || len(h.DataPoints) != 1 || h.DataPoints[0].Count != 2 {
		t.Fatalf("duration = %+v", got["gen_ai.client.inference.duration"])
	}
	dp := h.DataPoints[0]
	if v, _ := dp.Attributes.Value(AttrGenAIProviderName); v.AsString() != "aws.bedrock" {
		t.Errorf("provider.name = %q", v.AsString())
	}
	if v, _ := dp.Attributes.Value(AttrGenAIOperationName); v.AsString() != "chat" {
		t.Errorf("operation.name = %q", v.AsString())
	}
	in := got["gen_ai.client.inference.usage.input_tokens"].(metricdata.Sum[int64])
	if v, _ := in.DataPoints[0].Attributes.Value(AttrGenAITokenModality); v.AsString() != "text" {
		t.Errorf("token.modality = %q", v.AsString())
	}
}

func TestInstrumentTool_SemconvAndMetrics(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	reg, err := tool.NewRegistry(newAddTool(t))
	if err != nil {
		t.Fatal(err)
	}
	reg, err = InstrumentRegistry(reg, tp.Tracer("test"), WithCaptureContent(true), WithMeter(meter))
	if err != nil {
		t.Fatal(err)
	}
	res := tool.ExecuteCalls(context.Background(), reg, []schema.ToolCall{
		{ID: "call_7", Name: "add", Arguments: json.RawMessage(`{"a":2,"b":3}`)},
	})
	if res[0].Err != nil {
		t.Fatal(res[0].Err)
	}
	span := exp.GetSpans()[0]
	if span.SpanKind != trace.SpanKindInternal {
		t.Errorf("span kind = %v", span.SpanKind)
	}
	a := attrMap(span.Attributes)
	for k, want := range map[string]string{
		AttrGenAIOperationName:     "execute_tool",
		AttrGenAIToolName:          "add",
		AttrGenAIToolType:          "function",
		AttrGenAIToolDescription:   "Add",
		AttrGenAIToolCallID:        "call_7",
		AttrGenAIToolCallArguments: `{"a":2,"b":3}`,
		AttrGenAIToolCallResult:    `{"sum":5}`,
	} {
		if got := a[k].AsString(); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	h, ok := collect(t, reader)["gen_ai.execute_tool.duration"].(metricdata.Histogram[float64])
	if !ok || len(h.DataPoints) != 1 || h.DataPoints[0].Count != 1 {
		t.Fatalf("execute_tool.duration = %+v", h)
	}
}

func TestInstrumentTool_ContentOffByDefault(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tt := InstrumentTool(newAddTool(t), tp.Tracer("test"))
	if _, err := tt.ExecuteJSON(context.Background(), json.RawMessage(`{"a":1,"b":1}`)); err != nil {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	if _, ok := a[AttrGenAIToolCallArguments]; ok {
		t.Error("arguments recorded without WithCaptureContent")
	}
	if _, ok := a[AttrGenAIToolCallID]; ok {
		t.Error("call id recorded without one in the context")
	}
}

func TestSemconvMappings(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"google": "gcp.gemini", "bedrock": "aws.bedrock", "openai": "openai", "groq": "groq"} {
		if got := semconvProviderName(in); got != want {
			t.Errorf("semconvProviderName(%q) = %q", in, got)
		}
	}
	for in, want := range map[schema.StopReason]string{
		schema.StopReasonEndTurn: "stop", schema.StopReasonToolUse: "tool_call",
		schema.StopReasonMaxTokens: "length", schema.StopReasonRefusal: "content_filter",
	} {
		if got := semconvFinishReason(in); got != want {
			t.Errorf("semconvFinishReason(%q) = %q", in, got)
		}
	}
	if got := errorType(context.DeadlineExceeded); got != "timeout" {
		t.Errorf("errorType(deadline) = %q", got)
	}
	if got := errorType(errors.New("x")); got != "_OTHER" {
		t.Errorf("errorType(other) = %q", got)
	}
	if got := inputModality([]schema.Message{{Role: schema.RoleUser, Content: []schema.ContentPart{schema.ImagePartURL("u")}}}); got != "unknown" {
		t.Errorf("inputModality(image) = %q", got)
	}
}
