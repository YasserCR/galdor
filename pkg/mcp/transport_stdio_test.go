package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

// closeTracker records Close calls and fails them with err.
type closeTracker struct {
	io.Reader
	io.Writer
	closed int
	err    error
}

func (c *closeTracker) Close() error { c.closed++; return c.err }

func TestStdioTransport_Send(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tr := NewStdioTransport(strings.NewReader(""), &buf)
	if err := tr.Send(context.Background(), map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "{\"a\":1}\n" {
		t.Errorf("frame = %q, want one JSON line", buf.String())
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tr.Send(cancelled, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("Send on a cancelled context = %v", err)
	}
	if err := tr.Send(context.Background(), func() {}); err == nil || !strings.Contains(err.Error(), "encode frame") {
		t.Errorf("Send of an unencodable value = %v", err)
	}

	boom := errors.New("pipe broken")
	bad := NewStdioTransport(strings.NewReader(""), errWriter{boom})
	if err := bad.Send(context.Background(), 1); !errors.Is(err, boom) || !strings.Contains(err.Error(), "write frame") {
		t.Errorf("Send on a failing writer = %v", err)
	}

	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Send(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "transport closed") {
		t.Errorf("Send after Close = %v", err)
	}
	if buf.String() != "{\"a\":1}\n" {
		t.Errorf("failed sends wrote %q", buf.String())
	}
}

func TestStdioTransport_Recv(t *testing.T) {
	t.Parallel()
	long := `{"pad":"` + strings.Repeat("x", 10_000) + `"}`
	tr := NewStdioTransport(strings.NewReader("\r\n"+long+"\r\n"+`{"last":true}`), io.Discard)
	ctx := context.Background()

	got, err := tr.Recv(ctx)
	if err != nil || string(got) != long {
		t.Fatalf("Recv of a frame larger than the read buffer = %d bytes, %v", len(got), err)
	}
	got, err = tr.Recv(ctx)
	if err != nil || string(got) != `{"last":true}` {
		t.Fatalf("Recv of a final line without newline = %q, %v", got, err)
	}
	if _, err = tr.Recv(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("Recv at end of input = %v, want io.EOF", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = NewStdioTransport(strings.NewReader("{}\n"), io.Discard).Recv(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Recv on a cancelled context = %v", err)
	}

	boom := errors.New("read failed")
	if _, err = NewStdioTransport(io.MultiReader(strings.NewReader(`{"a"`), &failReader{boom}), io.Discard).Recv(ctx); !errors.Is(err, boom) {
		t.Errorf("Recv on a failing reader = %v, want it to wrap the read error", err)
	}
}

type failReader struct{ err error }

func (r *failReader) Read([]byte) (int, error) { return 0, r.err }

func TestStdioTransport_RejectsOversizeFrame(t *testing.T) {
	t.Parallel()
	huge := strings.Repeat("x", maxMessageBytes+1) + "\n{}\n"
	tr := NewStdioTransport(strings.NewReader(huge), io.Discard)
	if _, err := tr.Recv(context.Background()); err == nil || !strings.Contains(err.Error(), "frame exceeds") {
		t.Fatalf("Recv of an oversize frame = %v, want a size error", err)
	}
}

func TestStdioTransport_Close(t *testing.T) {
	t.Parallel()
	shared := &closeTracker{Reader: strings.NewReader(""), Writer: io.Discard}
	tr := NewStdioTransport(shared, shared)
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if shared.closed != 2 {
		t.Errorf("closes = %d, want the reader and the writer closed once each", shared.closed)
	}

	boom := errors.New("close failed")
	r := &closeTracker{Reader: strings.NewReader(""), err: errors.New("reader close failed")}
	w := &closeTracker{Writer: io.Discard, err: boom}
	if err := NewStdioTransport(r, w).Close(); !errors.Is(err, boom) {
		t.Errorf("Close = %v, want the writer's error", err)
	}
	if r.closed != 1 || w.closed != 1 {
		t.Errorf("reader closed %d, writer closed %d; want both", r.closed, w.closed)
	}
	r2 := &closeTracker{Reader: strings.NewReader(""), err: boom}
	if err := NewStdioTransport(r2, io.Discard).Close(); !errors.Is(err, boom) {
		t.Errorf("Close = %v, want the reader's error", err)
	}
}

func TestTransportAddr_WrongType(t *testing.T) {
	t.Parallel()
	tr := NewStdioTransport(strings.NewReader(""), io.Discard)
	if addr, ok := SSETransportAddr(tr); ok || addr != "" {
		t.Errorf("SSETransportAddr(stdio) = %q, %v", addr, ok)
	}
	if addr, ok := StreamableHTTPTransportAddr(tr); ok || addr != "" {
		t.Errorf("StreamableHTTPTransportAddr(stdio) = %q, %v", addr, ok)
	}
}
