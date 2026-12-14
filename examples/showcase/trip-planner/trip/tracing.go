// Package trip holds the two agents of the trip-planner showcase: a
// weather agent served over A2A, and a planner that delegates to it.
// The planner and weather commands run each in its own process.
package trip

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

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
