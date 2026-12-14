package trip

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
)

// TestOneTraceAcrossAgents runs the planner against the weather agent
// over HTTP, each with its own tracer provider as in two processes, and
// checks that every span of both lands in the planner's trace.
func TestOneTraceAcrossAgents(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	plannerTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	weatherTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))

	srv := httptest.NewUnstartedServer(nil)
	weather, err := NewWeather(WeatherConfig{
		Provider: Scripted, Model: kit.ScriptedModel,
		URL:    "http://" + srv.Listener.Addr().String(),
		Tracer: weatherTP.Tracer("weather"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = weather.Close() }()
	srv.Config.Handler = Traced(weatherTP.Tracer("weather"), "a2a serve", weather)
	srv.Start()
	defer srv.Close()

	var statuses []string
	answer, history, err := Plan(context.Background(), PlannerConfig{
		Provider: Scripted, Model: kit.ScriptedModel,
		WeatherURL: srv.URL,
		Tracer:     plannerTP.Tracer("planner"),
		OnStatus:   func(s string) { statuses = append(statuses, s) },
	}, "Plan 4 days in Lisbon in March.")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Lisbon", "17°C", "rain jacket", "$588"} {
		if !strings.Contains(answer, want) {
			t.Errorf("answer lacks %q: %s", want, answer)
		}
	}
	if len(history) != 2 || history[0].Worker != "weather" || history[1].Worker != "budget" {
		t.Errorf("delegations = %+v", history)
	}
	if len(statuses) == 0 {
		t.Error("no status update streamed from the weather agent")
	}

	spans := rec.Ended()
	var root, client, server trace.SpanContext
	var serverParent trace.SpanID
	weatherSpans := 0
	for _, s := range spans {
		switch s.Name() {
		case "invoke_agent trip-planner":
			root = s.SpanContext()
		case "a2a call weather":
			client = s.SpanContext()
		case "a2a serve":
			if server.IsValid() {
				continue // the agent card fetch, if any, comes first
			}
			server, serverParent = s.SpanContext(), s.Parent().SpanID()
		case "invoke_agent weather":
			weatherSpans++
		}
	}
	if !root.IsValid() || !client.IsValid() || !server.IsValid() || weatherSpans != 1 {
		t.Fatalf("missing spans: root=%v client=%v server=%v weather runs=%d", root.IsValid(), client.IsValid(), server.IsValid(), weatherSpans)
	}
	for _, s := range spans {
		if s.SpanContext().TraceID() != root.TraceID() {
			t.Errorf("span %q is in trace %s, not the planner's %s", s.Name(), s.SpanContext().TraceID(), root.TraceID())
		}
	}
	if serverParent != client.SpanID() {
		t.Errorf("the weather agent's server span is not a child of the planner's call")
	}
}
