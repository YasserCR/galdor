package observability

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/codes"

	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

type counter struct{ N int }

func TestTraceHooks_RunPlusNodeSpans(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	hooks := TraceHooks[counter](tr)

	r, err := graph.New[counter]().
		AddNode("a", func(_ context.Context, c counter) (counter, error) { c.N += 1; return c, nil }).
		AddNode("b", func(_ context.Context, c counter) (counter, error) { c.N += 10; return c, nil }).
		AddEdge(graph.START, "a").
		AddEdge("a", "b").
		AddEdge("b", graph.END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.InvokeWith(context.Background(), counter{}, graph.RunOptions[counter]{
		RunID: "run-1",
		Hooks: hooks,
	})
	if err != nil {
		t.Fatal(err)
	}
	if final.N != 11 {
		t.Errorf("N = %d", final.N)
	}
	_ = tp.ForceFlush(context.Background())

	spans := exp.GetSpans()
	// 1 run + 2 nodes = 3
	if len(spans) != 3 {
		t.Fatalf("spans = %d (%+v)", len(spans), spans)
	}
	var runs, nodes int
	for _, s := range spans {
		switch s.Name {
		case "invoke_workflow":
			runs++
			if !hasAttr(s.Attributes, AttrGenAIOperationName, OperationInvokeWorkflow) {
				t.Errorf("run span missing operation name: %+v", s.Attributes)
			}
			if !hasAttr(s.Attributes, AttrGaldorRunID, "run-1") {
				t.Errorf("run span missing run.id: %+v", s.Attributes)
			}
		case SpanGraphNode:
			nodes++
		}
	}
	if runs != 1 || nodes != 2 {
		t.Errorf("runs=%d nodes=%d", runs, nodes)
	}
}

func TestTraceHooks_RecordsNodeError(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	hooks := TraceHooks[counter](tr)

	boom := errors.New("boom")
	r, err := graph.New[counter]().
		AddNode("fail", func(_ context.Context, _ counter) (counter, error) { return counter{}, boom }).
		AddEdge(graph.START, "fail").
		AddEdge("fail", graph.END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.InvokeWith(context.Background(), counter{}, graph.RunOptions[counter]{
		RunID: "err-run",
		Hooks: hooks,
	}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	_ = tp.ForceFlush(context.Background())

	var runStatus, nodeStatus codes.Code
	for _, s := range exp.GetSpans() {
		switch s.Name {
		case "invoke_workflow":
			runStatus = s.Status.Code
		case SpanGraphNode:
			nodeStatus = s.Status.Code
		}
	}
	if nodeStatus != codes.Error {
		t.Errorf("node status = %v", nodeStatus)
	}
	if runStatus != codes.Error {
		t.Errorf("run status = %v (run hook should mark the error too)", runStatus)
	}
}

// TestTraceHooks_AsAgent names the run span after the agent and stamps
// the agent's name on the provider spans inside the run.
func TestTraceHooks_AsAgent(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	p := InstrumentProvider(fakeProvider{resp: &provider.Response{Message: schema.AssistantMessage("hi")}}, tr)
	r, err := graph.New[counter]().
		AddNode("model", func(ctx context.Context, c counter) (counter, error) {
			_, err := p.Generate(ctx, provider.Request{Model: "m"})
			return c, err
		}).
		AddEdge(graph.START, "model").
		AddEdge("model", graph.END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.InvokeWith(context.Background(), counter{}, graph.RunOptions[counter]{
		Hooks: TraceHooks[counter](tr, AsAgent("helper", "answers questions")),
	}); err != nil {
		t.Fatal(err)
	}
	var sawRun, sawChat bool
	for _, s := range exp.GetSpans() {
		switch s.Name {
		case "invoke_agent helper":
			sawRun = true
			if !hasAttr(s.Attributes, AttrGenAIOperationName, OperationInvokeAgent) ||
				!hasAttr(s.Attributes, AttrGenAIAgentName, "helper") ||
				!hasAttr(s.Attributes, AttrGenAIAgentDescription, "answers questions") {
				t.Errorf("run span attributes = %+v", s.Attributes)
			}
		case "chat m":
			sawChat = true
			if !hasAttr(s.Attributes, AttrGenAIAgentName, "helper") {
				t.Errorf("chat span missing agent name: %+v", s.Attributes)
			}
		}
	}
	if !sawRun || !sawChat {
		t.Errorf("run=%v chat=%v", sawRun, sawChat)
	}
}
