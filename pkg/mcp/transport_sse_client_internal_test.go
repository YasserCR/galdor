package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// pipedSSEServer answers the stream's GET with a body the test writes to,
// and every POST with post.
type pipedSSEServer struct {
	stream *io.PipeWriter
	post   func(r *http.Request) (*http.Response, error)
}

// newPipedSSEClient returns a client transport that talks to a
// pipedSSEServer without a network.
func newPipedSSEClient(t *testing.T, post func(r *http.Request) (*http.Response, error)) (*sseClientTransport, *pipedSSEServer) {
	t.Helper()
	pr, pw := io.Pipe()
	srv := &pipedSSEServer{stream: pw, post: post}
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			resp := cannedResponse(r, http.StatusOK, "")
			resp.Body = pr
			return resp, nil
		}
		return srv.post(r)
	})}
	tr, err := NewSSEClientTransport("http://mcp.test/sse", WithSSEHTTPClient(client))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = tr.Close()
		_ = pw.Close() // ends the stream reader
	})
	return tr.(*sseClientTransport), srv
}

// write sends text down the stream; it returns once the client has read
// it, or when the stream is closed at cleanup.
func (s *pipedSSEServer) write(text string) {
	_, _ = io.WriteString(s.stream, text)
}

func accepted(r *http.Request) (*http.Response, error) {
	return cannedResponse(r, http.StatusAccepted, ""), nil
}

func TestNewSSEClientTransport_Options(t *testing.T) {
	t.Parallel()
	if _, err := NewSSEClientTransport("http://"); err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("url without host = %v", err)
	}
	tr, err := NewSSEClientTransport("http://mcp.test", WithSSEHTTPClient(nil))
	if err != nil {
		t.Fatal(err)
	}
	if tr.(*sseClientTransport).client == nil {
		t.Error("WithSSEHTTPClient(nil) removed the default client")
	}
}

func TestSSEClientTransport_StreamEvents(t *testing.T) {
	t.Parallel()
	posted := make(chan string, 1)
	tr, srv := newPipedSSEClient(t, func(r *http.Request) (*http.Response, error) {
		posted <- r.URL.String()
		return accepted(r)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go srv.write(": keep-alive\n\nevent: endpoint\ndata: https://other.test/post?s=1\n\n" +
		"event: message\ndata: {\"jsonrpc\":\"2.0\",\ndata: \"id\":1}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":2}\n\n")
	if err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)); err != nil {
		t.Fatal(err)
	}
	if got := <-posted; got != "https://other.test/post?s=1" {
		t.Errorf("POST went to %q, want the absolute endpoint as announced", got)
	}
	// Data lines of one event join with a newline; an event with no
	// event: line is a message.
	for _, want := range []string{"{\"jsonrpc\":\"2.0\",\n\"id\":1}", `{"jsonrpc":"2.0","id":2}`} {
		got, err := tr.Recv(ctx)
		if err != nil || string(got) != want {
			t.Fatalf("Recv = %q, %v; want %q", got, err, want)
		}
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := tr.Recv(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Recv with nothing queued = %v, want context.Canceled", err)
	}
}

func TestSSEClientTransport_InvalidEndpoint(t *testing.T) {
	t.Parallel()
	tr, srv := newPipedSSEClient(t, accepted)
	go srv.write("event: endpoint\ndata: http://[::1\n\n")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := tr.Send(ctx, json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "invalid endpoint") {
		t.Fatalf("Send = %v, want an invalid-endpoint error", err)
	}
}

func TestSSEClientTransport_StreamRequestFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("dial refused")
	tr, err := NewSSEClientTransport("http://mcp.test/sse", WithSSEHTTPClient(&http.Client{
		Transport: rtFunc(func(*http.Request) (*http.Response, error) { return nil, boom }),
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tr.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tr.Send(ctx, json.RawMessage(`{}`)); !errors.Is(err, boom) {
		t.Fatalf("Send = %v, want the stream's request error", err)
	}
}

func TestSSEClientTransport_EndpointNeverAnnounced(t *testing.T) {
	t.Parallel()
	tr, _ := newPipedSSEClient(t, accepted)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tr.Send(ctx, json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send = %v, want context.Canceled while waiting for the endpoint", err)
	}
}

func TestSSEClientTransport_PostFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("connection reset")
	cases := []struct {
		name    string
		post    func(r *http.Request) (*http.Response, error)
		wantErr string
		wantIs  error
	}{
		{"request fails", func(*http.Request) (*http.Response, error) { return nil, boom }, "", boom},
		{"error status with body", func(r *http.Request) (*http.Response, error) {
			return cannedResponse(r, http.StatusBadRequest, " unknown session \n"), nil
		}, "server returned HTTP 400: unknown session", nil},
		{"error status without body", func(r *http.Request) (*http.Response, error) {
			return cannedResponse(r, http.StatusServiceUnavailable, ""), nil
		}, "server returned HTTP 503: 503 Service Unavailable", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr, srv := newPipedSSEClient(t, tc.post)
			go srv.write("event: endpoint\ndata: /messages\n\n")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("Send = %v, want %v", err, tc.wantIs)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("Send = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestSSEClientTransport_SendGuardsAndDrain(t *testing.T) {
	t.Parallel()
	const reply = `{"jsonrpc":"2.0","id":1,"result":{}}`
	tr, srv := newPipedSSEClient(t, func(r *http.Request) (*http.Response, error) {
		// This server answers in the POST body as well.
		return cannedResponse(r, http.StatusOK, " "+reply+" "), nil
	})
	go srv.write("event: endpoint\ndata: /messages\n\n")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)); err != nil {
		t.Fatal(err)
	}
	if err := tr.Send(ctx, func() {}); err == nil || !strings.Contains(err.Error(), "marshal request") {
		t.Errorf("Send of an unencodable value = %v", err)
	}
	_ = tr.Close()
	if err := tr.Send(ctx, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "transport closed") {
		t.Errorf("Send after Close = %v", err)
	}
	// What arrived before Close is still delivered, then io.EOF.
	got, err := tr.Recv(ctx)
	if err != nil || string(got) != reply {
		t.Fatalf("Recv after Close = %q, %v; want the queued reply", got, err)
	}
	if _, err = tr.Recv(ctx); !errors.Is(err, io.EOF) {
		t.Errorf("Recv once drained = %v, want io.EOF", err)
	}
}
