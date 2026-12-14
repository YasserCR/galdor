package observability

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/YasserCR/galdor/pkg/schema"
)

// WithMeter records the GenAI semantic conventions' client metrics on m:
// inference duration, time to first chunk for streamed calls, token
// counts per call, and token usage counters, plus the duration of tool
// executions when passed to InstrumentTool or InstrumentRegistry. Without
// it no metrics are recorded.
func WithMeter(m metric.Meter) InstrumentOption {
	return func(o *instrumentOpts) { o.meter = m }
}

// Bucket boundaries the semantic conventions recommend.
var (
	durationBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	tokenBuckets    = []float64{1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 16777216, 67108864}
)

// inferenceMetrics holds the instruments for provider calls. A nil
// *inferenceMetrics records nothing.
type inferenceMetrics struct {
	duration     metric.Float64Histogram
	firstChunk   metric.Float64Histogram
	inputTokens  metric.Int64Histogram
	outputTokens metric.Int64Histogram
	usageIn      metric.Int64Counter
	usageOut     metric.Int64Counter
	usageRead    metric.Int64Counter
	usageWrite   metric.Int64Counter
	usageReason  metric.Int64Counter
}

func newInferenceMetrics(m metric.Meter) *inferenceMetrics {
	if m == nil {
		return nil
	}
	// Instrument creation only fails on an invalid name or unit, which
	// these constants are not; a failed instrument is a no-op.
	im := &inferenceMetrics{}
	im.duration, _ = m.Float64Histogram("gen_ai.client.inference.duration",
		metric.WithUnit("s"), metric.WithDescription("GenAI client inference operation duration."),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	im.firstChunk, _ = m.Float64Histogram("gen_ai.client.inference.time_to_first_chunk",
		metric.WithUnit("s"), metric.WithDescription("Time from the start of a streamed inference operation to its first chunk."),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	im.inputTokens, _ = m.Int64Histogram("gen_ai.client.inference.operation.input_tokens",
		metric.WithUnit("{token}"), metric.WithDescription("Input tokens used per inference operation."),
		metric.WithExplicitBucketBoundaries(tokenBuckets...))
	im.outputTokens, _ = m.Int64Histogram("gen_ai.client.inference.operation.output_tokens",
		metric.WithUnit("{token}"), metric.WithDescription("Output tokens used per inference operation."),
		metric.WithExplicitBucketBoundaries(tokenBuckets...))
	counter := func(name, desc string) metric.Int64Counter {
		c, _ := m.Int64Counter(name, metric.WithUnit("{token}"), metric.WithDescription(desc))
		return c
	}
	im.usageIn = counter("gen_ai.client.inference.usage.input_tokens", "Input tokens used.")
	im.usageOut = counter("gen_ai.client.inference.usage.output_tokens", "Output tokens used.")
	im.usageRead = counter("gen_ai.client.inference.usage.cache_read.input_tokens", "Input tokens served from the provider's cache.")
	im.usageWrite = counter("gen_ai.client.inference.usage.cache_write.input_tokens", "Input tokens written to the provider's cache.")
	im.usageReason = counter("gen_ai.client.inference.usage.reasoning.output_tokens", "Output tokens spent reasoning.")
	return im
}

// call describes one provider call for the metrics.
type call struct {
	provider      string
	requestModel  string
	responseModel string
	inputModality string
	agent         string
	errType       string
}

func (c call) attrs() []attribute.KeyValue {
	kv := []attribute.KeyValue{
		attribute.String(AttrGenAIOperationName, OperationChat),
		attribute.String(AttrGenAIProviderName, c.provider),
	}
	if c.requestModel != "" {
		kv = append(kv, attribute.String(AttrGenAIRequestModel, c.requestModel))
	}
	if c.responseModel != "" {
		kv = append(kv, attribute.String(AttrGenAIResponseModel, c.responseModel))
	}
	if c.agent != "" {
		kv = append(kv, attribute.String(AttrGenAIAgentName, c.agent))
	}
	if c.errType != "" {
		kv = append(kv, attribute.String(AttrErrorType, c.errType))
	}
	return kv
}

// record reports a finished call. usage is nil when the call failed
// before reporting any.
func (im *inferenceMetrics) record(ctx context.Context, c call, elapsed time.Duration, usage *schema.Usage) {
	if im == nil {
		return
	}
	base := c.attrs()
	set := metric.WithAttributes(base...)
	im.duration.Record(ctx, elapsed.Seconds(), set)
	if usage == nil {
		return
	}
	im.inputTokens.Record(ctx, int64(usage.InputTokens), set)
	im.outputTokens.Record(ctx, int64(usage.OutputTokens), set)

	withModality := func(m string) metric.MeasurementOption {
		return metric.WithAttributes(append(base[:len(base):len(base)], attribute.String(AttrGenAITokenModality, m))...)
	}
	in := withModality(c.inputModality)
	add := func(ctr metric.Int64Counter, n int, opt metric.MeasurementOption) {
		if n > 0 {
			ctr.Add(ctx, int64(n), opt)
		}
	}
	add(im.usageIn, usage.InputTokens, in)
	add(im.usageOut, usage.OutputTokens, withModality("text"))
	add(im.usageRead, usage.CacheReadTokens, in)
	add(im.usageWrite, usage.CacheCreationTokens, in)
	add(im.usageReason, usage.ReasoningTokens, set)
}

func (im *inferenceMetrics) recordFirstChunk(ctx context.Context, c call, elapsed time.Duration) {
	if im == nil {
		return
	}
	im.firstChunk.Record(ctx, elapsed.Seconds(), metric.WithAttributes(c.attrs()...))
}

// newToolDuration returns the gen_ai.execute_tool.duration histogram, or
// nil without a meter.
func newToolDuration(m metric.Meter) metric.Float64Histogram {
	if m == nil {
		return nil
	}
	h, _ := m.Float64Histogram("gen_ai.execute_tool.duration",
		metric.WithUnit("s"), metric.WithDescription("The duration of a single tool execution."),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	return h
}
