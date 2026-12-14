package a2a_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/a2a"
)

// tracedPair serves an agent whose handler starts a span of its own,
// with the server and the client traced by separate TracerProviders that
// record into one recorder, as two processes would export to one store.
func tracedPair(t *testing.T, serverTraced bool) (*tracetest.SpanRecorder, *a2a.Client, trace.Tracer) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	clientTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	serverTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() {
		_ = clientTP.Shutdown(context.Background())
		_ = serverTP.Shutdown(context.Background())
	})
	agentTracer := serverTP.Tracer("agent")

	var srv *a2a.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv = a2a.NewServer(v1Card(ts.URL), a2a.HandlerFunc(func(ctx context.Context, task *a2a.Task) error {
		_, span := agentTracer.Start(ctx, "agent work")
		span.End()
		task.Status.State = a2a.TaskStateCompleted
		return nil
	}))
	t.Cleanup(func() { _ = srv.Close() })
	if serverTraced {
		srv.Tracer = serverTP.Tracer("a2a-server")
	}
	c := a2a.NewClient(ts.URL, a2a.WithTracer(clientTP.Tracer("a2a-client")))
	return rec, c, clientTP.Tracer("caller")
}

func spanNamed(t *testing.T, spans []sdktrace.ReadOnlySpan, name string, kind trace.SpanKind) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range spans {
		if s.Name() == name && s.SpanKind() == kind {
			return s
		}
	}
	var names []string
	for _, s := range spans {
		names = append(names, s.Name()+"/"+s.SpanKind().String())
	}
	t.Fatalf("no %s span %q among %v", kind, name, names)
	return nil
}

func attr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.String()
		}
	}
	return ""
}

// checkOneTrace checks that the caller's span, the client span, the
// server span and the agent's own span form one chain in one trace.
func checkOneTrace(t *testing.T, spans []sdktrace.ReadOnlySpan, method string) {
	t.Helper()
	root := spanNamed(t, spans, "plan", trace.SpanKindInternal)
	client := spanNamed(t, spans, method, trace.SpanKindClient)
	server := spanNamed(t, spans, method, trace.SpanKindServer)
	work := spanNamed(t, spans, "agent work", trace.SpanKindInternal)

	id := root.SpanContext().TraceID()
	for _, s := range []sdktrace.ReadOnlySpan{client, server, work} {
		if s.SpanContext().TraceID() != id {
			t.Errorf("span %q is in trace %s, want %s", s.Name(), s.SpanContext().TraceID(), id)
		}
	}
	if client.Parent().SpanID() != root.SpanContext().SpanID() {
		t.Errorf("client span's parent is not the caller's span")
	}
	if server.Parent().SpanID() != client.SpanContext().SpanID() || !server.Parent().IsRemote() {
		t.Errorf("server span's parent = %v, want the client span, remote", server.Parent())
	}
	if work.Parent().SpanID() != server.SpanContext().SpanID() {
		t.Errorf("the agent's span is not a child of the server span")
	}
	for _, s := range []sdktrace.ReadOnlySpan{client, server} {
		if got := attr(s, "rpc.system"); got != "jsonrpc" {
			t.Errorf("%s span rpc.system = %q", s.SpanKind(), got)
		}
		if got := attr(s, "rpc.method"); got != method {
			t.Errorf("%s span rpc.method = %q", s.SpanKind(), got)
		}
	}
	if attr(client, "server.address") == "" || attr(client, "server.port") == "" {
		t.Errorf("client span lacks server.address or server.port")
	}
}

func TestTracing_SendMessageJoinsCallersTrace(t *testing.T) {
	t.Parallel()
	rec, c, caller := tracedPair(t, true)
	ctx, root := caller.Start(context.Background(), "plan")
	if _, err := c.SendMessage(ctx, a2a.SendMessageRequest{Message: a2a.UserText("go")}); err != nil {
		t.Fatal(err)
	}
	root.End()
	checkOneTrace(t, rec.Ended(), a2a.MethodSendMessage)
}

func TestTracing_StreamJoinsCallersTrace(t *testing.T) {
	t.Parallel()
	rec, c, caller := tracedPair(t, true)
	ctx, root := caller.Start(context.Background(), "plan")
	events := 0
	for _, err := range c.SendStreamingMessage(ctx, a2a.SendMessageRequest{Message: a2a.UserText("go")}) {
		if err != nil {
			t.Fatal(err)
		}
		events++
	}
	root.End()
	if events == 0 {
		t.Fatal("no events streamed")
	}
	checkOneTrace(t, rec.Ended(), a2a.MethodSendStreamingMessage)
}

// A server without Tracer ignores the caller's traceparent: the agent's
// spans start a trace of their own, as before.
func TestTracing_ServerWithoutTracerIgnoresTraceparent(t *testing.T) {
	t.Parallel()
	rec, c, caller := tracedPair(t, false)
	ctx, root := caller.Start(context.Background(), "plan")
	if _, err := c.SendMessage(ctx, a2a.SendMessageRequest{Message: a2a.UserText("go")}); err != nil {
		t.Fatal(err)
	}
	root.End()
	spans := rec.Ended()
	work := spanNamed(t, spans, "agent work", trace.SpanKindInternal)
	if work.SpanContext().TraceID() == root.SpanContext().TraceID() {
		t.Error("the agent's span joined the caller's trace on a server without Tracer")
	}
}

// A client without WithTracer sends no trace headers, even when its
// context carries a span.
func TestTracing_ClientWithoutTracerSendsNoHeaders(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got http.Header
	var srv *a2a.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		srv.ServeHTTP(w, r)
	}))
	defer ts.Close()
	srv = a2a.NewServer(v1Card(ts.URL), nil)
	defer func() { _ = srv.Close() }()

	tp := sdktrace.NewTracerProvider()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	ctx, span := tp.Tracer("caller").Start(context.Background(), "plan")
	defer span.End()
	if _, err := a2a.NewClient(ts.URL).SendMessage(ctx, a2a.SendMessageRequest{Message: a2a.UserText("go")}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if v := got.Get("traceparent"); v != "" {
		t.Errorf("traceparent = %q, want none", v)
	}
}

// The method name comes from the caller, so a server span is named only
// after a method the protocol defines.
func TestTracing_UnknownMethodSpanName(t *testing.T) {
	t.Parallel()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	srv := a2a.NewServer(v1Card("http://agent.test"), nil)
	defer func() { _ = srv.Close() }()
	srv.Tracer = tp.Tracer("a2a-server")

	body := `{"jsonrpc":"2.0","id":1,"method":"Steal\nAll Secrets","params":{}}`
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(a2a.HeaderVersion, a2a.ProtocolVersion)
	srv.ServeHTTP(httptest.NewRecorder(), req)

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	if spans[0].Name() != "unknown" || attr(spans[0], "rpc.method") != "unknown" {
		t.Errorf("span %q rpc.method %q, want both unknown", spans[0].Name(), attr(spans[0], "rpc.method"))
	}
}

// A failed call marks the client span as an error.
func TestTracing_ClientSpanRecordsError(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer ts.Close()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	c := a2a.NewClient(ts.URL, a2a.WithTracer(tp.Tracer("a2a-client")))

	if _, err := c.SendMessage(context.Background(), a2a.SendMessageRequest{Message: a2a.UserText("go")}); err == nil {
		t.Fatal("SendMessage succeeded against a failing server")
	}
	for _, err := range c.SendStreamingMessage(context.Background(), a2a.SendMessageRequest{Message: a2a.UserText("go")}) {
		if err == nil {
			t.Fatal("stream yielded no error")
		}
	}
	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}
	for _, s := range spans {
		if s.Status().Code != codes.Error || !strings.Contains(s.Status().Description, "503") {
			t.Errorf("span %q status = %+v, want an error naming 503", s.Name(), s.Status())
		}
	}
}
