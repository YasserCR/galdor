package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// rtFunc is an http.RoundTripper backed by a function, so a test can
// answer the transport's POSTs without a network.
type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func cannedResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     strconv.Itoa(status) + " " + http.StatusText(status),
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

// newCannedHTTPClientTransport returns a client transport whose every
// POST is answered by answer.
func newCannedHTTPClientTransport(t *testing.T, answer rtFunc) *httpClientTransport {
	t.Helper()
	tr, err := NewStreamableHTTPClientTransport("http://mcp.test/mcp", WithHTTPClient(&http.Client{Transport: answer}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	return tr.(*httpClientTransport)
}

func TestNewStreamableHTTPClientTransport_Options(t *testing.T) {
	t.Parallel()
	if _, err := NewStreamableHTTPClientTransport("http://"); err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("url without host = %v", err)
	}
	tr, err := NewStreamableHTTPClientTransport("http://mcp.test", WithHTTPClient(nil))
	if err != nil {
		t.Fatal(err)
	}
	if tr.(*httpClientTransport).client == nil {
		t.Error("WithHTTPClient(nil) removed the default client")
	}
}

func TestHTTPClientTransport_SendHeaders(t *testing.T) {
	t.Parallel()
	var (
		mu   sync.Mutex
		seen []http.Header
	)
	tr := newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		return cannedResponse(r, http.StatusAccepted, ""), nil
	})
	ctx := context.Background()
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	for _, frame := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a b","` + meta[1:] + `}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"file:///ñ",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"greet",` + meta + `}}`,
	} {
		if err := tr.Send(ctx, json.RawMessage(frame)); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"file:///a b", "=?base64?ZmlsZTovLy/DsQ==?=", "greet"}
	for i, h := range seen {
		if h.Get("Mcp-Name") != want[i] || h.Get("MCP-Protocol-Version") != ProtocolVersion || h.Get("Mcp-Method") == "" {
			t.Errorf("request %d headers = %v, want Mcp-Name %q", i, h, want[i])
		}
	}
}

func TestHTTPClientTransport_SendFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("dial refused")
	cases := []struct {
		name    string
		answer  rtFunc
		wantErr string
		wantIs  error
	}{
		{"request fails", func(*http.Request) (*http.Response, error) { return nil, boom }, "", boom},
		{"error status, empty body", func(r *http.Request) (*http.Response, error) {
			return cannedResponse(r, http.StatusBadGateway, ""), nil
		}, "server returned HTTP 502: 502 Bad Gateway", nil},
		{"error status, plain body", func(r *http.Request) (*http.Response, error) {
			return cannedResponse(r, http.StatusUnauthorized, " token required \n"), nil
		}, "server returned HTTP 401: token required", nil},
		{"error status, a non-error JSON-RPC body", func(r *http.Request) (*http.Response, error) {
			return cannedResponse(r, http.StatusInternalServerError, `{"jsonrpc":"2.0","id":1,"result":{}}`), nil
		}, "server returned HTTP 500", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr := newCannedHTTPClientTransport(t, tc.answer)
			err := tr.Send(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("Send = %v, want %v", err, tc.wantIs)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("Send = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}

	tr := newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
		t.Error("an unencodable message was sent")
		return cannedResponse(r, http.StatusAccepted, ""), nil
	})
	if err := tr.Send(context.Background(), func() {}); err == nil || !strings.Contains(err.Error(), "marshal request") {
		t.Errorf("Send of an unencodable value = %v", err)
	}
	_ = tr.Close()
	if err := tr.Send(context.Background(), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "transport closed") {
		t.Errorf("Send after Close = %v", err)
	}
}

func TestHTTPClientTransport_DeliversEveryEvent(t *testing.T) {
	t.Parallel()
	const (
		note  = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progress":1}}`
		reply = `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`
	)
	tr := newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
		return cannedResponse(r, http.StatusOK, "event: message\ndata:\n\nevent: message\ndata: "+note+"\n\ndata: "+reply+"\n\n"), nil
	})
	ctx := context.Background()
	if err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{note, reply} {
		got, err := tr.Recv(ctx)
		if err != nil || string(got) != want {
			t.Fatalf("Recv = %s, %v; want %s", got, err, want)
		}
	}
	// The empty event produced nothing.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tr.Recv(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Recv with nothing queued = %v, want context.Canceled", err)
	}
}

func TestHTTPClientTransport_PassesNonJSONReplyThrough(t *testing.T) {
	t.Parallel()
	tr := newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
		return cannedResponse(r, http.StatusOK, "hello"), nil
	})
	ctx := context.Background()
	if err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)); err != nil {
		t.Fatal(err)
	}
	// It reaches the dispatch loop as is, which reports it as malformed.
	if got, err := tr.Recv(ctx); err != nil || string(got) != "hello" {
		t.Fatalf("Recv = %q, %v", got, err)
	}
}

func TestHTTPClientTransport_ToolsListShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		result string
		want   string
	}{
		{"result not an object", `"none"`, `"none"`},
		{"tools not an array", `{"tools":{}}`, `{"tools":{}}`},
		{"entry not an object", `{"tools":[7,{"name":"ok"}]}`, `{"tools":[{"name":"ok"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr := newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
				return cannedResponse(r, http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":`+tc.result+`}`), nil
			})
			ctx := context.Background()
			if err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)); err != nil {
				t.Fatal(err)
			}
			got, err := tr.Recv(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var m struct {
				Result json.RawMessage `json:"result"`
			}
			if err = json.Unmarshal(got, &m); err != nil {
				t.Fatalf("reply %s: %v", got, err)
			}
			if string(m.Result) != tc.want {
				t.Errorf("result = %s, want %s", m.Result, tc.want)
			}
		})
	}
}

// burst returns an SSE body of n reply events.
func burst(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(`data: {"jsonrpc":"2.0","id":` + strconv.Itoa(i+1) + `,"result":{}}` + "\n\n")
	}
	return b.String()
}

func TestHTTPClientTransport_Backpressure(t *testing.T) {
	t.Parallel()
	t.Run("context cancelled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		tr := newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
			cancel() // the caller gives up once the response is in hand
			return cannedResponse(r, http.StatusOK, burst(maxBufferedReplies+1)), nil
		})
		// Nobody receives: the queue fills and the reply that does not
		// fit waits on the context rather than being dropped.
		if err := tr.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("Send = %v, want context.Canceled", err)
		}
		_ = tr.Close()
		n := 0
		for {
			if _, err := tr.Recv(context.Background()); err != nil {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("Recv = %v, want io.EOF once drained", err)
				}
				break
			}
			n++
		}
		if n > maxBufferedReplies {
			t.Errorf("queued replies = %d, more than the %d the queue holds", n, maxBufferedReplies)
		}
	})
	t.Run("transport closed", func(t *testing.T) {
		t.Parallel()
		var tr *httpClientTransport
		tr = newCannedHTTPClientTransport(t, func(r *http.Request) (*http.Response, error) {
			_ = tr.Close()
			return cannedResponse(r, http.StatusOK, burst(maxBufferedReplies+1)), nil
		})
		err := tr.Send(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err == nil || !strings.Contains(err.Error(), "transport closed") {
			t.Fatalf("Send = %v, want a transport-closed error", err)
		}
	})
}
