package observability

import (
	"context"
	"reflect"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/graph"
)

// TraceHooks returns a graph.Hooks[S] that emits one root span per
// run and one child span per node hop. The hooks are designed to be
// dropped straight into graph.RunOptions[S].Hooks:
//
//	hooks := observability.TraceHooks[MyState](tracer)
//	final, err := r.InvokeWith(ctx, initial, graph.RunOptions[MyState]{
//	    Hooks: hooks,
//	    RunID: "abc-123",
//	})
//
// Span layout:
//
//	invoke_workflow                (BeforeRun → AfterRun)
//	├── galdor.graph.node          (BeforeNode → AfterNode for node 1)
//	├── galdor.graph.node          (...                       node 2)
//	└── galdor.graph.node          (...                       node N)
//
// Spans from InstrumentProvider and InstrumentTool nest inside the
// node span automatically because BeforeNode returns a ctx carrying
// the node span.
func TraceHooks[S any](tracer trace.Tracer, opts ...TraceOption) graph.Hooks[S] {
	if tracer == nil {
		panic("observability: nil tracer")
	}
	cfg := traceOpts{}
	for _, o := range opts {
		o(&cfg)
	}
	runName, runAttrs := spanName(OperationInvokeWorkflow, ""), []attribute.KeyValue{
		attribute.String(AttrGenAIOperationName, OperationInvokeWorkflow),
	}
	if cfg.agentName != "" {
		runName = spanName(OperationInvokeAgent, cfg.agentName)
		runAttrs = []attribute.KeyValue{
			attribute.String(AttrGenAIOperationName, OperationInvokeAgent),
			attribute.String(AttrGenAIAgentName, cfg.agentName),
		}
		if cfg.agentDescription != "" {
			runAttrs = append(runAttrs, attribute.String(AttrGenAIAgentDescription, cfg.agentDescription))
		}
	}

	return graph.Hooks[S]{
		BeforeRun: func(ctx context.Context, runID string, _ S) context.Context {
			var zero S
			ctx = WithRunID(ctx, runID)
			ctx = WithAgentName(ctx, cfg.agentName)
			ctx, span := tracer.Start(ctx, runName, trace.WithSpanKind(trace.SpanKindInternal),
				trace.WithAttributes(runAttrs...),
				trace.WithAttributes(
					attribute.String(AttrGaldorRunID, runID),
					attribute.String(AttrGaldorStateGo, reflect.TypeOf(zero).String()),
				))
			return context.WithValue(ctx, runSpanKey{}, span)
		},
		AfterRun: func(ctx context.Context, _ string, _ S, err error) {
			span, ok := ctx.Value(runSpanKey{}).(trace.Span)
			if !ok || span == nil {
				return
			}
			if err != nil {
				recordSpanError(span, err, errorType(err))
			}
			span.End()
		},
		BeforeNode: func(ctx context.Context, runID, node string, step int, _ S) context.Context {
			ctx, span := tracer.Start(ctx, SpanGraphNode, trace.WithAttributes(
				attribute.String(AttrGaldorRunID, runID),
				attribute.String(AttrGaldorNode, node),
				attribute.Int(AttrGaldorStep, step),
			))
			return context.WithValue(ctx, nodeSpanKey{}, span)
		},
		AfterNode: func(ctx context.Context, _, _ string, _ int, _ S, err error) {
			span, ok := ctx.Value(nodeSpanKey{}).(trace.Span)
			if !ok || span == nil {
				return
			}
			if err != nil {
				recordSpanError(span, err, errorType(err))
			}
			span.End()
		},
	}
}

// runSpanKey and nodeSpanKey are DISTINCT ctx-key types. They must be
// separate types, not two pointers to one zero-size struct: Go may give two
// distinct zero-size allocations the SAME address, which would collide the
// run-span and node-span keys. Distinct types compare unequal regardless of
// size (the interface comparison includes the dynamic type).
type (
	runSpanKey  struct{}
	nodeSpanKey struct{}
)

// TraceOption configures TraceHooks.
type TraceOption func(*traceOpts)

type traceOpts struct {
	agentName        string
	agentDescription string
}

// AsAgent marks the graph as an LLM-driven agent, such as the one
// agent.NewReAct builds. The run span becomes "invoke_agent {name}" with
// gen_ai.operation.name "invoke_agent" and gen_ai.agent.name, instead of
// "invoke_workflow", and provider and tool spans inside the run carry the
// agent name. description is optional.
func AsAgent(name, description string) TraceOption {
	return func(o *traceOpts) {
		o.agentName = name
		o.agentDescription = description
	}
}
