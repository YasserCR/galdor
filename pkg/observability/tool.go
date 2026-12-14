package observability

import (
	"context"
	"encoding/json"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/internal/jsonschema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// InstrumentTool returns a tool.AnyTool that wraps t and emits a
// span around every ExecuteJSON call, following the GenAI semantic
// conventions for tool execution: named "execute_tool {tool}", of kind
// INTERNAL. Span attributes carry the tool name, type, description and
// call ID (when the call runs through tool.ExecuteCalls) plus input /
// output byte sizes; errors are
// recorded via OpenTelemetry's RecordError + SetStatus(Error, ...)
// with an error.type. WithCaptureContent adds the call's arguments
// and result; WithMeter records gen_ai.execute_tool.duration.
//
// The wrapper exposes the same Name / Description / Schema as the
// underlying tool so registries can hold either form without code
// changes elsewhere.
func InstrumentTool(t tool.AnyTool, tracer trace.Tracer, opts ...InstrumentOption) tool.AnyTool {
	if t == nil {
		panic("observability: nil tool")
	}
	if tracer == nil {
		panic("observability: nil tracer")
	}
	cfg := instrumentOpts{}
	for _, o := range opts {
		o(&cfg)
	}
	return newInstrumentedTool(t, tracer, cfg.captureContent, newToolDuration(cfg.meter))
}

func newInstrumentedTool(t tool.AnyTool, tracer trace.Tracer, capture bool, duration metric.Float64Histogram) *instrumentedTool {
	return &instrumentedTool{inner: t, tracer: tracer, capture: capture, duration: duration}
}

// InstrumentRegistry returns a fresh registry whose tools are each
// wrapped through InstrumentTool. The original registry is left
// untouched. Returns an error only if the wrapped registry rejects
// a duplicate name (which the caller's own AnyTool implementations
// would have to produce — galdor's typedTool always uses the
// underlying tool's Name).
func InstrumentRegistry(r *tool.Registry, tracer trace.Tracer, opts ...InstrumentOption) (*tool.Registry, error) {
	if r == nil {
		panic("observability: nil registry")
	}
	if tracer == nil {
		panic("observability: nil tracer")
	}
	cfg := instrumentOpts{}
	for _, o := range opts {
		o(&cfg)
	}
	duration := newToolDuration(cfg.meter) // one histogram shared by every tool
	originals := r.Tools()
	wrapped := make([]tool.AnyTool, 0, len(originals))
	for _, t := range originals {
		wrapped = append(wrapped, newInstrumentedTool(t, tracer, cfg.captureContent, duration))
	}
	return tool.NewRegistry(wrapped...)
}

type instrumentedTool struct {
	inner    tool.AnyTool
	tracer   trace.Tracer
	capture  bool
	duration metric.Float64Histogram // nil without WithMeter
}

func (i *instrumentedTool) Name() string               { return i.inner.Name() }
func (i *instrumentedTool) Description() string        { return i.inner.Description() }
func (i *instrumentedTool) Schema() *jsonschema.Schema { return i.inner.Schema() }

func (i *instrumentedTool) ExecuteJSON(ctx context.Context, raw json.RawMessage) (out json.RawMessage, err error) {
	start := time.Now()
	attrs := []attribute.KeyValue{
		attribute.String(AttrGenAIOperationName, OperationExecuteTool),
		attribute.String(AttrGenAIToolName, i.inner.Name()),
		attribute.String(AttrGenAIToolType, "function"),
		attribute.Int(AttrGaldorToolInputSize, len(raw)),
	}
	agent := agentFromContext(ctx)
	if agent != "" {
		attrs = append(attrs, attribute.String(AttrGenAIAgentName, agent))
	}
	if d := i.inner.Description(); d != "" {
		attrs = append(attrs, attribute.String(AttrGenAIToolDescription, d))
	}
	if id := tool.CallIDFromContext(ctx); id != "" {
		attrs = append(attrs, attribute.String(AttrGenAIToolCallID, id))
	}
	if i.capture && len(raw) > 0 {
		attrs = append(attrs, attribute.String(AttrGenAIToolCallArguments, string(raw)))
	}
	ctx, span := i.tracer.Start(ctx, spanName(OperationExecuteTool, i.inner.Name()), trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attrs...))
	if runID := resolveRunID(ctx); runID != "" {
		span.SetAttributes(attribute.String(AttrGaldorRunID, runID))
	}
	if label := SpanLabelFromContext(ctx); label != "" {
		span.SetAttributes(attribute.String(AttrGaldorSpanLabel, label))
	}
	defer func() {
		errType := ""
		if err != nil {
			errType = errorType(err)
			recordSpanError(span, err, errType)
		} else {
			span.SetAttributes(attribute.Int(AttrGaldorToolOutputSize, len(out)))
			if i.capture && len(out) > 0 {
				span.SetAttributes(attribute.String(AttrGenAIToolCallResult, string(out)))
			}
		}
		if i.duration != nil {
			kv := []attribute.KeyValue{
				attribute.String(AttrGenAIOperationName, OperationExecuteTool),
				attribute.String(AttrGenAIToolName, i.inner.Name()),
				attribute.String(AttrGenAIToolType, "function"),
			}
			if agent != "" {
				kv = append(kv, attribute.String(AttrGenAIAgentName, agent))
			}
			if errType != "" {
				kv = append(kv, attribute.String(AttrErrorType, errType))
			}
			i.duration.Record(context.WithoutCancel(ctx), time.Since(start).Seconds(), metric.WithAttributes(kv...))
		}
		span.End()
	}()
	return i.inner.ExecuteJSON(ctx, raw)
}
