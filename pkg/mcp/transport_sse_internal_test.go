package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// streamWriter is an http.ResponseWriter and http.Flusher that records
// what an SSE handler writes and signals its first flush.
type streamWriter struct {
	header  http.Header
	failErr error // when set, every Write fails with it

	mu      sync.Mutex
	buf     bytes.Buffer
	status  int
	flushed chan struct{}
	once    sync.Once
}

func newStreamWriter() *streamWriter {
	return &streamWriter{header: http.Header{}, flushed: make(chan struct{})}
}

func (w *streamWriter) Header() http.Header { return w.header }

func (w *streamWriter) Write(p []byte) (int, error) {
	if w.failErr != nil {
		return 0, w.failErr
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *streamWriter) WriteHeader(code int) {
	w.mu.Lock()
	w.status = code
	w.mu.Unlock()
}

func (w *streamWriter) Flush() { w.once.Do(func() { close(w.flushed) }) }

func (w *streamWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// plainWriter is an http.ResponseWriter that cannot stream.
type plainWriter struct {
	header http.Header
	status int
}

func (w *plainWriter) Header() http.Header         { return w.header }
func (w *plainWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *plainWriter) WriteHeader(code int)        { w.status = code }

func newTestSSETransport(t *testing.T) *sseTransport {
	t.Helper()
	tr := newSSETransport("127.0.0.1:0")
	if err := tr.StartError(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

// openSession runs handleSSE on w until the returned stop is called, and
// returns once the endpoint event is out.
func openSession(t *testing.T, tr *sseTransport, w *streamWriter) (sessionID string, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.handleSSE(w, httptest.NewRequest(http.MethodGet, "/sse", nil).WithContext(ctx))
	}()
	select {
	case <-w.flushed:
	case <-time.After(5 * time.Second):
		t.Fatal("no endpoint event")
	}
	tr.mu.Lock()
	sessionID = tr.session.id
	tr.mu.Unlock()
	return sessionID, func() { cancel(); <-done }
}

func TestSSETransport_BindError(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	tr := NewSSETransport(ln.Addr().String())
	defer func() { _ = tr.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := NewServer(nil, ServerInfo{}).Serve(ctx, tr); err == nil {
		t.Fatal("Serve on an SSE transport that failed to bind = nil, want the bind error")
	}
}

func TestSSETransport_ListenerFailureEndsRecv(t *testing.T) {
	t.Parallel()
	tr := newTestSSETransport(t)
	_ = tr.ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tr.Recv(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("Recv after the listener failed = %v, want io.EOF", err)
	}
}

func TestSSETransport_StreamingUnsupported(t *testing.T) {
	t.Parallel()
	tr := newTestSSETransport(t)
	w := &plainWriter{header: http.Header{}}
	tr.handleSSE(w, httptest.NewRequest(http.MethodGet, "/sse", nil))
	if w.status != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500 for a writer that cannot flush", w.status)
	}
	if err := tr.Send(context.Background(), map[string]int{}); err == nil || !strings.Contains(err.Error(), "no active session") {
		t.Errorf("Send = %v, want no active session", err)
	}
}

func TestSSETransport_SessionLifecycle(t *testing.T) {
	t.Parallel()
	tr := newTestSSETransport(t)
	ctx := context.Background()
	w := newStreamWriter()
	id, stop := openSession(t, tr, w)
	if !strings.Contains(w.String(), "event: endpoint\ndata: /messages?sessionId="+id+"\n\n") {
		t.Errorf("stream = %q, want the endpoint event", w.String())
	}
	if err := tr.Send(ctx, map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), "event: message\ndata: {\"n\":1}\n\n") {
		t.Errorf("stream = %q, want the message event", w.String())
	}

	// The client goes away: the session is gone with it.
	stop()
	if err := tr.Send(ctx, map[string]int{"n": 2}); err == nil || !strings.Contains(err.Error(), "no active session") {
		t.Errorf("Send after the stream ended = %v, want no active session", err)
	}
}

func TestSSETransport_SendErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tr := newTestSSETransport(t)
	boom := errors.New("connection reset")
	w := newStreamWriter()
	w.failErr = boom
	_, stop := openSession(t, tr, w)
	defer stop()
	if err := tr.Send(ctx, 1); !errors.Is(err, boom) || !strings.Contains(err.Error(), "sse write") {
		t.Errorf("Send on a broken stream = %v, want the write error", err)
	}
	if err := tr.Send(ctx, func() {}); err == nil || !strings.Contains(err.Error(), "encode frame") {
		t.Errorf("Send of an unencodable value = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := tr.Send(cancelled, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("Send on a cancelled context = %v", err)
	}

	// A session whose stream has ended but is still the active one.
	tr.mu.Lock()
	ended := &sseSession{id: "ended", closed: make(chan struct{})}
	ended.close()
	prev := tr.session
	tr.session = ended
	tr.mu.Unlock()
	if err := tr.Send(ctx, 1); err == nil || !strings.Contains(err.Error(), "session closed") {
		t.Errorf("Send on an ended session = %v, want session closed", err)
	}
	tr.mu.Lock()
	tr.session = prev
	tr.mu.Unlock()

	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Send(ctx, 1); err == nil || !strings.Contains(err.Error(), "transport closed") {
		t.Errorf("Send after Close = %v", err)
	}
}

func TestSSETransport_PostHandling(t *testing.T) {
	t.Parallel()
	tr := newTestSSETransport(t)
	w := newStreamWriter()
	id, stop := openSession(t, tr, w)
	defer stop()
	url := "/messages?sessionId=" + id
	post := func(ctx context.Context, method, body, origin string) int {
		r := httptest.NewRequest(method, url, strings.NewReader(body)).WithContext(ctx)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		tr.handlePost(rec, r)
		return rec.Code
	}
	ctx := context.Background()

	if code := post(ctx, http.MethodGet, "", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /messages = %d, want 405", code)
	}
	if code := post(ctx, http.MethodPost, `{}`, "http://evil.example"); code != http.StatusForbidden {
		t.Errorf("foreign Origin = %d, want 403", code)
	}
	if code := post(ctx, http.MethodPost, strings.Repeat("x", maxMessageBytes+1), ""); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize body = %d, want 413", code)
	}

	// Fill the queue nobody is draining; the next POST waits for room,
	// and gives up when its client does.
	for i := range cap(tr.incoming) {
		if code := post(ctx, http.MethodPost, `{"n":`+strconv.Itoa(i)+`}`, ""); code != http.StatusAccepted {
			t.Fatalf("POST %d = %d, want 202", i, code)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if code := post(cancelled, http.MethodPost, `{}`, ""); code != http.StatusRequestTimeout {
		t.Errorf("POST to a full queue by a departed client = %d, want 408", code)
	}

	// Queued bodies are still delivered after Close, then io.EOF.
	_ = tr.Close()
	n := 0
	for {
		b, err := tr.Recv(ctx)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("Recv = %v, want io.EOF after the queue", err)
			}
			break
		}
		if !strings.HasPrefix(string(b), `{"n":`) {
			t.Errorf("Recv = %s", b)
		}
		n++
	}
	if n != cap(tr.incoming) {
		t.Errorf("delivered %d queued bodies, want %d", n, cap(tr.incoming))
	}
}

func TestSSETransport_RecvCancelled(t *testing.T) {
	t.Parallel()
	tr := newTestSSETransport(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tr.Recv(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Recv = %v, want context.Canceled", err)
	}
}
