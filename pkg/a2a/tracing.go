package a2a

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// traceContext carries a trace across a call in the W3C traceparent and
// tracestate headers. It is used directly, not through the global
// propagator, so propagation works without global OpenTelemetry setup.
var traceContext = propagation.TraceContext{}

// WithTracer traces the client's calls with tracer. Each JSON-RPC call
// runs in a client span named after its method, a stream until it ends,
// and sends the span's trace context in the W3C traceparent header. A
// Server with Tracer set continues that trace, so the remote agent's
// spans join the caller's.
func WithTracer(tracer trace.Tracer) ClientOption {
	return func(c *Client) { c.tracer = tracer }
}

// startClientSpan starts the client span for one call, or returns ctx
// and a nil span when the client has no tracer.
func (c *Client) startClientSpan(ctx context.Context, method, rawURL string) (context.Context, trace.Span) {
	if c.tracer == nil {
		return ctx, nil
	}
	attrs := []attribute.KeyValue{
		attribute.String("rpc.system", "jsonrpc"),
		attribute.String("rpc.method", method),
	}
	if u, err := url.Parse(rawURL); err == nil {
		attrs = append(attrs, hostAttrs(u.Host)...)
	}
	return c.tracer.Start(ctx, method,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...))
}

// endSpan records err on span, when there is one, and ends it.
func endSpan(span trace.Span, err error) {
	if span == nil {
		return
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// injectTrace writes ctx's trace context into h when the client traces.
func (c *Client) injectTrace(ctx context.Context, h http.Header) {
	if c.tracer != nil {
		traceContext.Inject(ctx, propagation.HeaderCarrier(h))
	}
}

// knownMethods are the JSON-RPC methods a server span may be named after.
var knownMethods = map[string]bool{
	MethodSendMessage: true, MethodSendStreamingMessage: true,
	MethodGetTask: true, MethodListTasks: true, MethodCancelTask: true,
	MethodSubscribeToTask: true, MethodCreatePushConfig: true,
	MethodGetPushConfig: true, MethodListPushConfigs: true,
	MethodDeletePushConfig: true, MethodGetExtendedAgentCard: true,
	MethodTasksSend: true, MethodTasksGet: true,
}

// startServerSpan continues the trace named by r's traceparent header in
// a server span for method, when the server has a Tracer. The returned
// request carries the span in its context.
func (s *Server) startServerSpan(r *http.Request, method string) (*http.Request, trace.Span) {
	if s.Tracer == nil {
		return r, nil
	}
	if !knownMethods[method] {
		// The method comes from the caller: keep unknown values out of
		// span names and attributes.
		method = "unknown"
	}
	ctx := traceContext.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	attrs := append([]attribute.KeyValue{
		attribute.String("rpc.system", "jsonrpc"),
		attribute.String("rpc.method", method),
	}, hostAttrs(r.Host)...)
	ctx, span := s.Tracer.Start(ctx, method,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...))
	return r.WithContext(ctx), span
}

// hostAttrs returns server.address and, when present, server.port for a
// host[:port] value.
func hostAttrs(hostport string) []attribute.KeyValue {
	if hostport == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return []attribute.KeyValue{attribute.String("server.address", hostport)}
	}
	attrs := []attribute.KeyValue{attribute.String("server.address", host)}
	if p, err := strconv.Atoi(port); err == nil {
		attrs = append(attrs, attribute.Int("server.port", p))
	}
	return attrs
}

// recordStreamError wraps a stream's yield so the first error it passes
// on is kept in *errp, for the stream's span.
func recordStreamError(yield func(StreamResponse, error) bool, errp *error) func(StreamResponse, error) bool {
	return func(ev StreamResponse, err error) bool {
		if err != nil && *errp == nil {
			*errp = err
		}
		return yield(ev, err)
	}
}
