package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/tool"
)

// chanTransport hands the frames pushed on in to Recv one at a time, so a
// test knows exactly when the serve loop has taken a frame.
type chanTransport struct {
	in   chan []byte
	done chan struct{}
	once sync.Once

	mu   sync.Mutex
	sent []any
}

func newChanTransport() *chanTransport {
	return &chanTransport{in: make(chan []byte), done: make(chan struct{})}
}

func (c *chanTransport) Send(_ context.Context, msg any) error {
	c.mu.Lock()
	c.sent = append(c.sent, msg)
	c.mu.Unlock()
	return nil
}

func (c *chanTransport) Recv(ctx context.Context) ([]byte, error) {
	select {
	case b := <-c.in:
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	}
}

func (c *chanTransport) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

// TestServe_BoundsConcurrentDispatch fills every dispatch slot with a
// tool that blocks and hands the loop one request more: the extra one
// must wait for a slot, and cancelling must still end Serve once the
// running tools have stopped.
func TestServe_BoundsConcurrentDispatch(t *testing.T) {
	t.Parallel()
	var started atomic.Int32
	type in struct{}
	block, err := tool.NewTool("block", "Blocks until cancelled", func(ctx context.Context, _ in) (struct{}, error) {
		started.Add(1)
		<-ctx.Done()
		return struct{}{}, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewRegistry(block)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(reg, ServerInfo{Name: "srv"})
	tr := newChanTransport()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, tr) }()

	for i := range maxConcurrentDispatch + 1 {
		frame := `{"jsonrpc":"2.0","id":` + strconv.Itoa(i+1) + `,"method":"tools/call","params":{"name":"block","arguments":{}}}`
		select {
		case tr.in <- []byte(frame):
		case <-time.After(5 * time.Second):
			t.Fatalf("serve loop stopped taking frames after %d", i)
		}
	}
	// The loop holds the extra request; every slot is taken.
	deadline := time.Now().Add(5 * time.Second)
	for started.Load() < maxConcurrentDispatch && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// No slot has been freed, so the request over the limit cannot be
	// running.
	if n := started.Load(); n != maxConcurrentDispatch {
		t.Fatalf("running tools = %d, want %d", n, maxConcurrentDispatch)
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve = %v, want nil after cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancellation")
	}
}

func TestServe_TransportErrorReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("link down")
	tr := &failingRecvTransport{err: boom}
	err := NewServer(nil, ServerInfo{}).Serve(context.Background(), tr)
	if !errors.Is(err, boom) {
		t.Fatalf("Serve = %v, want the transport error", err)
	}
	if !tr.closed {
		t.Error("Serve did not close the transport")
	}
}

type failingRecvTransport struct {
	err    error
	closed bool
}

func (f *failingRecvTransport) Send(context.Context, any) error      { return nil }
func (f *failingRecvTransport) Recv(context.Context) ([]byte, error) { return nil, f.err }
func (f *failingRecvTransport) Close() error                         { f.closed = true; return nil }

func TestStartError_PlainTransport(t *testing.T) {
	t.Parallel()
	// A transport without a listener has no bind error to report: a clean
	// EOF is a clean exit.
	tr := newChanTransport()
	_ = tr.Close()
	if err := NewServer(nil, ServerInfo{}).Serve(context.Background(), tr); err != nil {
		t.Fatalf("Serve = %v, want nil on EOF", err)
	}
}

func TestErrorReply_Shape(t *testing.T) {
	t.Parallel()
	r := errorReply(nil, ErrCodeInternalError, "msg", "")
	if string(r.ID) != "null" || r.Error.Data != nil {
		t.Errorf("errorReply without id or detail = %+v", r)
	}
	r = errorReply(json.RawMessage(`7`), ErrCodeInvalidParams, "msg", "why")
	if string(r.ID) != "7" || string(r.Error.Data) != `{"detail":"why"}` {
		t.Errorf("errorReply = id %s data %s", r.ID, r.Error.Data)
	}
}
