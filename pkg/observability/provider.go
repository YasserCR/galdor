package observability

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// InstrumentOption configures InstrumentProvider, InstrumentTool and
// InstrumentRegistry.
type InstrumentOption func(*instrumentOpts)

type instrumentOpts struct {
	captureContent   bool
	captureReasoning bool
	meter            metric.Meter
}

// WithCaptureContent records content on the spans: the request messages
// (gen_ai.input.messages), the response message (gen_ai.output.messages)
// and the tools offered (gen_ai.tool.definitions) on provider spans, and
// the call's arguments and result (gen_ai.tool.call.arguments,
// gen_ai.tool.call.result) on tool spans. Replay needs it. Off by default
// because prompts frequently contain user PII, secrets or proprietary
// data that shouldn't end up in a shared trace store without explicit
// consent. Turn it on for local debugging and eval runs.
func WithCaptureContent(enabled bool) InstrumentOption {
	return func(o *instrumentOpts) { o.captureContent = enabled }
}

// WithCaptureReasoning records the model's reasoning, as reasoning
// parts: in gen_ai.output.messages for the response and, with
// WithCaptureContent, in gen_ai.input.messages for the earlier assistant
// turns the request sends back. The reasoning is read from thinking
// parts, so it only appears when the provider surfaces them. Off by
// default because reasoning is frequently more sensitive than the final
// answer; without it no reasoning is recorded anywhere. Replay matches
// requests without their reasoning, so a run recorded without it still
// replays.
func WithCaptureReasoning(enabled bool) InstrumentOption {
	return func(o *instrumentOpts) { o.captureReasoning = enabled }
}

// InstrumentProvider returns a provider.Provider that wraps p and emits a
// span around every Generate / Stream call, following the GenAI semantic
// conventions for inference spans: named "chat {model}", of kind CLIENT,
// with the request parameters, response model and ID, finish reasons,
// token usage and, on failure, error.type.
//
// The underlying provider's Name() and Capabilities() pass through
// without instrumentation overhead.
func InstrumentProvider(p provider.Provider, tracer trace.Tracer, opts ...InstrumentOption) provider.Provider {
	if p == nil {
		panic("observability: nil provider")
	}
	if tracer == nil {
		panic("observability: nil tracer")
	}
	cfg := instrumentOpts{}
	for _, o := range opts {
		o(&cfg)
	}
	return &instrumentedProvider{
		inner:   p,
		tracer:  tracer,
		opts:    cfg,
		metrics: newInferenceMetrics(cfg.meter),
	}
}

type instrumentedProvider struct {
	inner   provider.Provider
	tracer  trace.Tracer
	opts    instrumentOpts
	metrics *inferenceMetrics
}

func (i *instrumentedProvider) Name() string                        { return i.inner.Name() }
func (i *instrumentedProvider) Capabilities() provider.Capabilities { return i.inner.Capabilities() }

// spanName is "{operation} {model}", or the operation alone.
func spanName(operation, target string) string {
	if target == "" {
		return operation
	}
	return operation + " " + target
}

// startSpan opens the span for one call and stamps the request side.
func (i *instrumentedProvider) startSpan(ctx context.Context, req provider.Request, streaming bool) (context.Context, trace.Span, call) {
	c := call{
		provider:      semconvProviderName(i.inner.Name()),
		requestModel:  req.Model,
		inputModality: inputModality(req.Messages),
		agent:         agentFromContext(ctx),
	}
	outputType := "text"
	if req.ResponseFormat != nil {
		outputType = "json"
	}
	attrs := []attribute.KeyValue{
		attribute.String(AttrGenAIOperationName, OperationChat),
		attribute.String(AttrGenAIProviderName, c.provider),
		attribute.String(AttrGenAIRequestModel, req.Model),
		attribute.String(AttrGenAIOutputType, outputType),
		attribute.Bool(AttrGaldorStreaming, streaming),
	}
	if c.agent != "" {
		attrs = append(attrs, attribute.String(AttrGenAIAgentName, c.agent))
	}
	if req.MaxTokens != nil {
		attrs = append(attrs, attribute.Int(AttrGenAIRequestMaxTokens, *req.MaxTokens))
	}
	if req.Temperature != nil {
		attrs = append(attrs, attribute.Float64(AttrGenAIRequestTemperature, *req.Temperature))
	}
	if req.TopP != nil {
		attrs = append(attrs, attribute.Float64(AttrGenAIRequestTopP, *req.TopP))
	}
	if len(req.StopSequences) > 0 {
		attrs = append(attrs, attribute.StringSlice(AttrGenAIRequestStopSequences, req.StopSequences))
	}
	ctx, span := i.tracer.Start(ctx, spanName(OperationChat, req.Model),
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	if runID := resolveRunID(ctx); runID != "" {
		span.SetAttributes(attribute.String(AttrGaldorRunID, runID))
	}
	if label := SpanLabelFromContext(ctx); label != "" {
		span.SetAttributes(attribute.String(AttrGaldorSpanLabel, label))
	}
	if i.opts.captureContent {
		captureRequestContent(span, req, i.opts.captureReasoning)
	}
	return ctx, span, c
}

func (i *instrumentedProvider) Generate(ctx context.Context, req provider.Request) (resp *provider.Response, err error) {
	start := time.Now()
	ctx, span, c := i.startSpan(ctx, req, false)
	defer func() {
		var usage *schema.Usage
		if err != nil {
			c.errType = errorType(err)
			recordSpanError(span, err, c.errType)
		} else if resp != nil {
			c.responseModel = resp.Model
			usage = &resp.Usage
			setResponseAttrs(span, resp.ID, resp.Model, resp.StopReason, resp.Usage)
			captureResponseContent(span, resp.Message, i.opts)
		}
		i.metrics.record(ctx, c, time.Since(start), usage)
		span.End()
	}()
	return i.inner.Generate(ctx, req)
}

func (i *instrumentedProvider) Stream(ctx context.Context, req provider.Request) (provider.StreamReader, error) {
	start := time.Now()
	ctx, span, c := i.startSpan(ctx, req, true)
	reader, err := i.inner.Stream(ctx, req)
	if err != nil {
		c.errType = errorType(err)
		recordSpanError(span, err, c.errType)
		i.metrics.record(ctx, c, time.Since(start), nil)
		span.End()
		return nil, err
	}
	is := &instrumentedStream{
		inner:   reader,
		span:    span,
		opts:    i.opts,
		metrics: i.metrics,
		call:    c,
		start:   start,
		done:    make(chan struct{}),
	}
	go is.watchAbandon(ctx)
	return is, nil
}

// recordSpanError marks span as failed with err and its error.type.
func recordSpanError(span trace.Span, err error, errType string) {
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	span.SetAttributes(attribute.String(AttrErrorType, errType))
}

// setResponseAttrs stamps the response ID, model, finish reason and usage.
func setResponseAttrs(span trace.Span, id, model string, stop schema.StopReason, u schema.Usage) {
	attrs := []attribute.KeyValue{
		attribute.Int(AttrGenAIUsageInputTokens, u.InputTokens),
		attribute.Int(AttrGenAIUsageOutputTokens, u.OutputTokens),
	}
	if id != "" {
		attrs = append(attrs, attribute.String(AttrGenAIResponseID, id))
	}
	if model != "" {
		attrs = append(attrs, attribute.String(AttrGenAIResponseModel, model))
	}
	if stop != "" {
		attrs = append(attrs,
			attribute.StringSlice(AttrGenAIResponseFinish, []string{semconvFinishReason(stop)}),
			attribute.String(AttrGaldorStopReason, string(stop)))
	}
	if u.CacheReadTokens > 0 {
		attrs = append(attrs, attribute.Int(AttrGenAIUsageCacheReadInputTokens, u.CacheReadTokens))
	}
	if u.CacheCreationTokens > 0 {
		attrs = append(attrs, attribute.Int(AttrGenAIUsageCacheWriteInputTokens, u.CacheCreationTokens))
	}
	if u.ReasoningTokens > 0 {
		attrs = append(attrs, attribute.Int(AttrGenAIUsageReasoningOutputTokens, u.ReasoningTokens))
	}
	if u.WebSearches > 0 {
		attrs = append(attrs, attribute.Int(AttrGaldorUsageWebSearches, u.WebSearches))
	}
	span.SetAttributes(attrs...)
}

// captureRequestContent records the request messages, the tools offered
// and the tool choice. Gated by the caller on WithCaptureContent. The
// reasoning of earlier assistant turns, sent back in the messages, is
// recorded only with withReasoning (WithCaptureReasoning).
func captureRequestContent(span trace.Span, req provider.Request, withReasoning bool) {
	if v := encodeInputMessages(req.Messages, withReasoning); v != "" {
		span.SetAttributes(attribute.String(AttrGenAIInputMessages, v))
	}
	if v := encodeToolDefinitions(req.Tools); v != "" {
		span.SetAttributes(attribute.String(AttrGenAIToolDefinitions, v))
	}
	if req.ToolChoice != "" {
		span.SetAttributes(attribute.String(AttrGaldorToolChoice, string(req.ToolChoice)))
	}
	if v := encodeJSON(req.ProviderTools); len(req.ProviderTools) > 0 && v != "" {
		span.SetAttributes(attribute.String(AttrGaldorProviderTools, v))
	}
}

// captureResponseContent records the response message as far as the
// options allow: all of it with WithCaptureContent (reasoning only with
// WithCaptureReasoning too), only its reasoning with WithCaptureReasoning
// alone, nothing otherwise.
func captureResponseContent(span trace.Span, msg schema.Message, o instrumentOpts) {
	if !o.captureContent {
		if !o.captureReasoning {
			return
		}
		msg = reasoningOnly(msg)
	}
	if v := encodeOutputMessage(msg, o.captureReasoning); v != "" {
		span.SetAttributes(attribute.String(AttrGenAIOutputMessages, v))
	}
}

// reasoningOnly is m with everything but its reasoning removed.
func reasoningOnly(m schema.Message) schema.Message {
	out := schema.Message{Role: m.Role}
	for _, p := range m.Content {
		if p.Type == schema.ContentTypeThinking || p.Type == schema.ContentTypeRedactedThinking {
			out.Content = append(out.Content, p)
		}
	}
	return out
}

// instrumentedStream wraps a StreamReader so the span ends only when
// the consumer finishes draining the stream (or closes it). Final
// usage and stop reason — both observed on the terminal event — are
// recorded as span attributes.
type instrumentedStream struct {
	inner      provider.StreamReader
	span       trace.Span
	opts       instrumentOpts
	metrics    *inferenceMetrics
	call       call
	start      time.Time
	firstChunk bool // first chunk of output seen

	// The response message, assembled when content capture is on: text
	// and tool calls from the deltas, reasoning from the terminal event.
	text      []byte
	toolOrder []string
	tools     map[string]*schema.ToolCall
	thinking  []schema.ContentPart
	stopMsg   *schema.Message // the terminal event's message, when it carries more than reasoning

	final struct {
		stop    schema.StopReason
		usage   schema.Usage
		model   string
		id      string
		hasStop bool
	}
	mu    sync.Mutex    // guards ended (Recv/Close vs the ctx watcher)
	ended bool          // span already ended
	done  chan struct{} // closed when the span ends; stops the ctx watcher
}

// watchAbandon ends the span if ctx is cancelled before the stream is drained
// or closed. Without this, a consumer that walks away from the stream (never
// reaching EOF, never calling Close) leaks an open span forever. The
// cancellation path records the error and ends the span WITHOUT touching the
// content buffers (which only the consumer goroutine mutates), so it stays
// race-free against an in-flight Recv.
func (s *instrumentedStream) watchAbandon(ctx context.Context) {
	select {
	case <-ctx.Done():
		s.mu.Lock()
		if s.ended {
			s.mu.Unlock()
			return
		}
		s.ended = true
		close(s.done)
		s.mu.Unlock()
		c := s.call
		c.errType = errorType(ctx.Err())
		recordSpanError(s.span, ctx.Err(), c.errType)
		s.metrics.record(context.WithoutCancel(ctx), c, time.Since(s.start), nil)
		s.span.End()
	case <-s.done:
	}
}

func (s *instrumentedStream) Recv(ctx context.Context) (provider.Event, error) {
	ev, err := s.inner.Recv(ctx)
	if err == nil && !s.firstChunk && isOutputChunk(ev) {
		s.firstChunk = true
		elapsed := time.Since(s.start)
		s.span.SetAttributes(attribute.Float64(AttrGenAIResponseTimeToFirstChunk, elapsed.Seconds()))
		s.metrics.recordFirstChunk(ctx, s.call, elapsed)
	}
	switch {
	case errors.Is(err, io.EOF):
		s.endSpan(ctx, nil)
	case err != nil:
		s.endSpan(ctx, err)
	case ev.Type == provider.EventMessageStart:
		if ev.Model != "" {
			s.final.model = ev.Model
		}
		if ev.ResponseID != "" {
			s.final.id = ev.ResponseID
		}
	case ev.Type == provider.EventContentDelta && s.opts.captureContent:
		s.text = append(s.text, ev.ContentDelta...)
	case ev.Type == provider.EventToolCallDelta && s.opts.captureContent && ev.ToolCallDelta != nil:
		s.addToolDelta(ev.ToolCallDelta)
	case ev.Type == provider.EventMessageStop:
		s.final.stop = ev.StopReason
		s.final.usage = ev.Usage
		s.final.hasStop = true
		if ev.Model != "" {
			s.final.model = ev.Model
		}
		if ev.ResponseID != "" {
			s.final.id = ev.ResponseID
		}
		if (s.opts.captureContent || s.opts.captureReasoning) && ev.Message != nil {
			for _, p := range ev.Message.Content {
				if p.Type == schema.ContentTypeThinking || p.Type == schema.ContentTypeRedactedThinking {
					s.thinking = append(s.thinking, p)
				}
			}
			// A terminal message with text or tool calls is the
			// adapter's own assembly of the reply; prefer it.
			if s.opts.captureContent && messageHasNonThinking(ev.Message) {
				cp := *ev.Message
				s.stopMsg = &cp
			}
		}
	}
	return ev, err
}

// addToolDelta folds a tool-call fragment into the assembled message.
func (s *instrumentedStream) addToolDelta(d *provider.ToolCallDelta) {
	if d.ID == "" {
		return
	}
	if s.tools == nil {
		s.tools = map[string]*schema.ToolCall{}
	}
	tc, ok := s.tools[d.ID]
	if !ok {
		tc = &schema.ToolCall{ID: d.ID}
		s.tools[d.ID] = tc
		s.toolOrder = append(s.toolOrder, d.ID)
	}
	if d.Name != "" {
		tc.Name = d.Name
	}
	if d.Signature != "" {
		tc.Signature = d.Signature
	}
	tc.Arguments = append(tc.Arguments, d.ArgumentsDelta...)
}

// isOutputChunk reports whether ev carries new, non-empty output.
func isOutputChunk(ev provider.Event) bool {
	switch ev.Type {
	case provider.EventContentDelta:
		return ev.ContentDelta != ""
	case provider.EventToolCallDelta:
		return ev.ToolCallDelta != nil
	}
	return false
}

func (s *instrumentedStream) Close() error {
	s.endSpan(context.Background(), nil)
	return s.inner.Close()
}

// assembledMessage returns the streamed reply: the adapter's terminal
// message when it carries text or tool calls, otherwise the text and tool
// calls rebuilt from the deltas. Reasoning comes from the terminal event.
// A terminal message that holds the reply's content (provider tool parts,
// cited text) but no tool calls leaves them to the deltas, as
// provider.CollectStream reads them; they are recorded from there.
func (s *instrumentedStream) assembledMessage() schema.Message {
	if s.stopMsg != nil {
		if len(s.stopMsg.ToolCalls) == 0 && len(s.toolOrder) > 0 {
			msg := *s.stopMsg
			for _, id := range s.toolOrder {
				msg.ToolCalls = append(msg.ToolCalls, *s.tools[id])
			}
			return msg
		}
		return *s.stopMsg
	}
	msg := schema.Message{Role: schema.RoleAssistant}
	msg.Content = append(msg.Content, s.thinking...)
	if len(s.text) > 0 {
		msg.Content = append(msg.Content, schema.TextPart(string(s.text)))
	}
	for _, id := range s.toolOrder {
		msg.ToolCalls = append(msg.ToolCalls, *s.tools[id])
	}
	return msg
}

// messageHasNonThinking reports whether m carries any content other than
// reasoning (text, images, tool calls).
func messageHasNonThinking(m *schema.Message) bool {
	if len(m.ToolCalls) > 0 {
		return true
	}
	for _, p := range m.Content {
		if p.Type != schema.ContentTypeThinking && p.Type != schema.ContentTypeRedactedThinking {
			return true
		}
	}
	return false
}

func (s *instrumentedStream) endSpan(ctx context.Context, err error) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	close(s.done) // stop the abandonment watcher
	s.mu.Unlock()
	c := s.call
	c.responseModel = s.final.model
	var usage *schema.Usage
	if err != nil {
		c.errType = errorType(err)
		recordSpanError(s.span, err, c.errType)
	}
	if s.final.hasStop {
		usage = &s.final.usage
		setResponseAttrs(s.span, s.final.id, s.final.model, s.final.stop, s.final.usage)
	}
	captureResponseContent(s.span, s.assembledMessage(), s.opts)
	s.metrics.record(context.WithoutCancel(ctx), c, time.Since(s.start), usage)
	s.span.End()
}
