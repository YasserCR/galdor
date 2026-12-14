// Package trip holds the two agents of the trip-planner showcase: a
// weather agent served over A2A, and a planner that delegates to it.
// The planner and weather commands run each in its own process.
package trip

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/observability"
)

// Tracing exports a service's spans to the SQLite file at path, which
// both processes share and the galdor dashboard reads.
func Tracing(service, path string) (*sdktrace.TracerProvider, error) {
	exp, err := observability.NewSQLiteExporter(path)
	if err != nil {
		return nil, err
	}
	return sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(time.Second)),
		sdktrace.WithResource(resource.NewSchemaless(semconv.ServiceName(service))),
	), nil
}

// Shutdown flushes and stops tp.
func Shutdown(tp *sdktrace.TracerProvider) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tp.Shutdown(ctx)
}

var propagator = propagation.TraceContext{}

// tracingTransport starts a client span for each request and sends its
// trace context in the W3C traceparent header.
type tracingTransport struct {
	base   http.RoundTripper
	tracer trace.Tracer
	peer   string
}

// TracingClient returns an HTTP client whose requests carry the
// caller's trace context to peer.
func TracingClient(tracer trace.Tracer, peer string) *http.Client {
	return &http.Client{Transport: &tracingTransport{base: http.DefaultTransport, tracer: tracer, peer: peer}}
}

func (t *tracingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, span := t.tracer.Start(req.Context(), "a2a call "+t.peer,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("server.address", req.URL.Host)))
	defer span.End()
	req = req.Clone(ctx)
	propagator.Inject(ctx, propagation.HeaderCarrier(req.Header))
	return t.base.RoundTrip(req)
}

// Traced continues the trace a request's traceparent header names, so
// the work h does joins the caller's trace.
func Traced(tracer trace.Tracer, name string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}
