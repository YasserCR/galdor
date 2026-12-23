package observability

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// TestConstructors_PanicOnNil checks that every constructor rejects a nil
// dependency with a panic naming it, instead of failing later on first use.
func TestConstructors_PanicOnNil(t *testing.T) {
	t.Parallel()
	_, tp := newRecorder(t)
	tr := tp.Tracer("test")
	r, err := graph.New[counter]().
		AddNode("a", func(_ context.Context, c counter) (counter, error) { return c, nil }).
		AddEdge(graph.START, "a").
		AddEdge("a", graph.END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	exp := newSQLiteExporter(t)
	reg, err := tool.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var nilTracer trace.Tracer
	for _, tc := range []struct {
		name string
		fn   func()
		want string
	}{
		{"provider", func() { InstrumentProvider(nil, tr) }, "observability: nil provider"},
		{"provider tracer", func() { InstrumentProvider(fakeProvider{}, nilTracer) }, "observability: nil tracer"},
		{"tool", func() { InstrumentTool(nil, tr) }, "observability: nil tool"},
		{"tool tracer", func() { InstrumentTool(newAddTool(t), nilTracer) }, "observability: nil tracer"},
		{"registry", func() { _, _ = InstrumentRegistry(nil, tr) }, "observability: nil registry"},
		{"registry tracer", func() { _, _ = InstrumentRegistry(reg, nilTracer) }, "observability: nil tracer"},
		{"trace hooks tracer", func() { TraceHooks[counter](nilTracer) }, "observability: nil tracer"},
		{"graph spec exporter", func() { RecordGraphSpec[counter](nil, r) }, "observability: nil exporter"},
		{"graph spec runnable", func() { RecordGraphSpec[counter](exp, nil) }, "observability: nil runnable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				got := recover()
				if got != tc.want {
					t.Errorf("panic = %v, want %q", got, tc.want)
				}
			}()
			tc.fn()
		})
	}
}

// TestTraceHooks_AfterWithoutBefore checks that the After hooks are a
// no-op on a context that carries no span, as when a BeforeRun or
// BeforeNode hook earlier in a merged chain failed.
func TestTraceHooks_AfterWithoutBefore(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	hooks := TraceHooks[counter](tp.Tracer("test"))
	hooks.AfterNode(context.Background(), "run", "a", 1, counter{}, errors.New("boom"))
	hooks.AfterRun(context.Background(), "run", counter{}, errors.New("boom"))
	if n := len(exp.GetSpans()); n != 0 {
		t.Errorf("spans = %d, want 0", n)
	}
}

func TestInstrumentProvider_JSONOutputAndTopP(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	p := InstrumentProvider(fakeProvider{resp: &provider.Response{Message: schema.AssistantMessage(`{"a":1}`)}}, tp.Tracer("test"))
	topP := 0.9
	if _, err := p.Generate(context.Background(), provider.Request{
		Model:          "m",
		TopP:           &topP,
		ResponseFormat: &provider.ResponseFormat{Type: provider.ResponseFormatJSONObject},
	}); err != nil {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	if got := a[AttrGenAIOutputType].AsString(); got != "json" {
		t.Errorf("output.type = %q, want json", got)
	}
	if got := a[AttrGenAIRequestTopP].AsFloat64(); got != 0.9 {
		t.Errorf("request.top_p = %v, want 0.9", got)
	}
	if _, ok := a[AttrGenAIRequestMaxTokens]; ok {
		t.Error("max_tokens recorded although the request set none")
	}
}

// TestInstrumentProvider_FailedCallMetrics checks the metric attributes
// of a failed call made on behalf of an agent: the agent name and the
// error type are recorded, and no token usage is.
func TestInstrumentProvider_FailedCallMetrics(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	p := InstrumentProvider(fakeProvider{err: provider.ErrAuth}, tp.Tracer("test"), WithMeter(meter))
	ctx := WithAgentName(context.Background(), "planner")
	if _, err := p.Generate(ctx, provider.Request{Model: "m"}); !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	if got := a[AttrGenAIAgentName].AsString(); got != "planner" {
		t.Errorf("span agent.name = %q", got)
	}
	got := collect(t, reader)
	h, ok := got["gen_ai.client.inference.duration"].(metricdata.Histogram[float64])
	if !ok || len(h.DataPoints) != 1 {
		t.Fatalf("duration = %+v", got["gen_ai.client.inference.duration"])
	}
	attrs := h.DataPoints[0].Attributes
	if v, _ := attrs.Value(AttrGenAIAgentName); v.AsString() != "planner" {
		t.Errorf("duration agent.name = %q", v.AsString())
	}
	if v, _ := attrs.Value(AttrErrorType); v.AsString() != "auth" {
		t.Errorf("duration error.type = %q", v.AsString())
	}
	if _, ok := attrs.Value(AttrGenAIResponseModel); ok {
		t.Error("response.model recorded for a call that got no response")
	}
	for _, name := range []string{
		"gen_ai.client.inference.operation.input_tokens",
		"gen_ai.client.inference.usage.input_tokens",
	} {
		if _, ok := got[name]; ok {
			t.Errorf("%s recorded for a failed call", name)
		}
	}
}

// TestInstrumentTool_AgentLabelAndErrorMetrics covers a tool run inside an
// agent, under a span label, that fails.
func TestInstrumentTool_AgentLabelAndErrorMetrics(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	failing, err := tool.NewTool("explode", "", func(_ context.Context, _ addIn) (addOut, error) {
		return addOut{}, errors.New("boom")
	})
	if err != nil {
		t.Fatal(err)
	}
	tt := InstrumentTool(failing, tp.Tracer("test"), WithCaptureContent(true), WithMeter(meter))
	ctx := WithSpanLabel(WithAgentName(context.Background(), "planner"), "step 3")
	if _, err := tt.ExecuteJSON(ctx, json.RawMessage(`{"a":1,"b":2}`)); err == nil {
		t.Fatal("expected error")
	}
	span := exp.GetSpans()[0]
	if span.Name != "execute_tool explode" {
		t.Errorf("span name = %q", span.Name)
	}
	a := attrMap(span.Attributes)
	for k, want := range map[string]string{
		AttrGenAIAgentName:         "planner",
		AttrGaldorSpanLabel:        "step 3",
		AttrErrorType:              "_OTHER",
		AttrGenAIToolCallArguments: `{"a":1,"b":2}`,
	} {
		if got := a[k].AsString(); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	// No description was given, and a failed call has no result.
	for _, k := range []string{AttrGenAIToolDescription, AttrGenAIToolCallResult, AttrGaldorToolOutputSize} {
		if _, ok := a[k]; ok {
			t.Errorf("%s recorded", k)
		}
	}
	h, ok := collect(t, reader)["gen_ai.execute_tool.duration"].(metricdata.Histogram[float64])
	if !ok || len(h.DataPoints) != 1 || h.DataPoints[0].Count != 1 {
		t.Fatalf("execute_tool.duration = %+v", h)
	}
	attrs := h.DataPoints[0].Attributes
	if v, _ := attrs.Value(AttrGenAIAgentName); v.AsString() != "planner" {
		t.Errorf("duration agent.name = %q", v.AsString())
	}
	if v, _ := attrs.Value(AttrErrorType); v.AsString() != "_OTHER" {
		t.Errorf("duration error.type = %q", v.AsString())
	}
}
