package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOriginAllowed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		origin string
		want   bool
	}{
		{"", true},
		{"http://localhost:3000", true},
		{"http://127.0.0.1", true},
		{"http://127.9.9.9:80", true},
		{"http://[::1]:8080", true},
		{"http://evil.example", false},
		{"http://10.0.0.1", false},
		{"http://[::1", false}, // unparseable
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got := originAllowed(r); got != tc.want {
			t.Errorf("originAllowed(%q) = %v, want %v", tc.origin, got, tc.want)
		}
	}
}

func TestCheckHeaders(t *testing.T) {
	t.Parallel()
	msg := func(method, name, uri string) postMessage {
		var m postMessage
		m.Method, m.Params.Name, m.Params.URI = method, name, uri
		return m
	}
	cases := []struct {
		name    string
		headers map[string]string
		msg     postMessage
		wantMsg string // "" means valid
	}{
		{"list", map[string]string{"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": "tools/list"}, msg("tools/list", "", ""), ""},
		{"method missing", map[string]string{"MCP-Protocol-Version": ProtocolVersion}, msg("tools/list", "", ""), "Mcp-Method header is required"},
		{"prompt name", map[string]string{"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": "prompts/get", "Mcp-Name": "p"}, msg("prompts/get", "p", ""), ""},
		{"resource uri", map[string]string{"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": "resources/read", "Mcp-Name": "file:///a"},
			msg("resources/read", "", "file:///a"), ""},
		{"resource uri mismatch", map[string]string{"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": "resources/read", "Mcp-Name": "file:///b"},
			msg("resources/read", "", "file:///a"), `"file:///b" does not match body value "file:///a"`},
		{"malformed name", map[string]string{"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": "tools/call", "Mcp-Name": "=?base64?***?="},
			msg("tools/call", "echo", ""), "Mcp-Name header value is malformed"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		for k, v := range tc.headers {
			r.Header.Set(k, v)
		}
		code, text := checkHeaders(r, tc.msg, ProtocolVersion)
		if tc.wantMsg == "" {
			if code != 0 {
				t.Errorf("%s: rejected with %d %q", tc.name, code, text)
			}
			continue
		}
		if code != ErrCodeHeaderMismatch || !strings.Contains(text, tc.wantMsg) {
			t.Errorf("%s: = %d %q, want %d containing %q", tc.name, code, text, ErrCodeHeaderMismatch, tc.wantMsg)
		}
	}
}

func TestStatusFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reply string
		want  int
	}{
		{`{"jsonrpc":"2.0","id":1,"result":{}}`, http.StatusOK},
		{`not json`, http.StatusOK},
		{`{"error":{"code":-32020,"message":"m"}}`, http.StatusBadRequest},
		{`{"error":{"code":-32021,"message":"m"}}`, http.StatusBadRequest},
		{`{"error":{"code":-32022,"message":"m"}}`, http.StatusBadRequest},
		{`{"error":{"code":-32601,"message":"m"}}`, http.StatusNotFound},
		{`{"error":{"code":-32602,"message":"m"}}`, http.StatusOK},
	}
	for _, tc := range cases {
		if got := statusFor([]byte(tc.reply)); got != tc.want {
			t.Errorf("statusFor(%s) = %d, want %d", tc.reply, got, tc.want)
		}
	}
}

func TestReplaceID(t *testing.T) {
	t.Parallel()
	got, err := replaceID([]byte(`{"id":1,"method":"m"}`), json.RawMessage(`"h7"`))
	if err != nil || string(got) != `{"id":"h7","method":"m"}` {
		t.Errorf("replaceID = %s, %v", got, err)
	}
	got, err = replaceID([]byte(`{"error":{}}`), nil)
	if err != nil || string(got) != `{"error":{},"id":null}` {
		t.Errorf("replaceID with no id = %s, %v; want a null id", got, err)
	}
	if _, err = replaceID([]byte(`[1]`), json.RawMessage(`1`)); err == nil {
		t.Error("replaceID accepted a body that is not an object")
	}
}

// newTestHTTPTransport returns an unserved transport whose handler the
// test calls directly.
func newTestHTTPTransport(t *testing.T) *streamableHTTPTransport {
	t.Helper()
	tr := newStreamableHTTPTransport("127.0.0.1:0")
	if err := tr.StartError(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

func postTo(ctx context.Context, tr *streamableHTTPTransport, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	tr.handle(w, r)
	return w
}

func TestStreamableHTTPHandler_Responses(t *testing.T) {
	t.Parallel()
	tr := newTestHTTPTransport(t)
	ctx := context.Background()

	w := httptest.NewRecorder()
	tr.handle(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d, want 405", w.Code)
	}

	w = postTo(ctx, tr, `not json`)
	var reply rpcMessage
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("parse error body %q: %v", w.Body.String(), err)
	}
	if w.Code != http.StatusBadRequest || reply.Error == nil || reply.Error.Code != ErrCodeParseError || string(reply.ID) != "null" {
		t.Errorf("unparseable body = %d %s, want 400 with a parse error", w.Code, w.Body.String())
	}

	// A cancellation is acknowledged without reaching the server: over
	// HTTP a client cancels by closing its request.
	w = postTo(ctx, tr, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	if w.Code != http.StatusAccepted {
		t.Errorf("cancellation = %d, want 202", w.Code)
	}
	recvCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tr.Recv(recvCtx); !errors.Is(err, context.Canceled) {
		t.Errorf("Recv = %v, want nothing queued", err)
	}
}

func TestStreamableHTTPHandler_ClosedTransport(t *testing.T) {
	t.Parallel()
	tr := newTestHTTPTransport(t)
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"notification": `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		"request":      `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
	} {
		w := postTo(context.Background(), tr, body)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s on a closed transport = %d, want 503", name, w.Code)
		}
	}
	if _, err := tr.Recv(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Recv on a closed transport = %v, want io.EOF", err)
	}
}

func TestStreamableHTTPHandler_ClientGoneBeforeDelivery(t *testing.T) {
	t.Parallel()
	tr := newTestHTTPTransport(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Nobody receives, and the client has already gone: the handler
	// gives up without writing and forgets the request.
	w := postTo(ctx, tr, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if w.Body.Len() != 0 {
		t.Errorf("handler wrote %q for a departed client", w.Body.String())
	}
	tr.mu.Lock()
	n := len(tr.pending)
	tr.mu.Unlock()
	if n != 0 {
		t.Errorf("pending requests = %d, want 0", n)
	}
}

func TestStreamableHTTPHandler_CloseWhileAwaitingReply(t *testing.T) {
	t.Parallel()
	tr := newTestHTTPTransport(t)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postTo(context.Background(), tr, `{"jsonrpc":"2.0","id":1,"method":"ping"}`) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body, err := tr.Recv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m rpcMessage
	if err = json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if string(m.ID) == "1" {
		t.Errorf("request reached the server with the client's id %s, want the transport's own", m.ID)
	}
	if err = tr.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-done:
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503 when the transport closes before the reply", w.Code)
		}
	case <-ctx.Done():
		t.Fatal("handler did not return after Close")
	}
}

func TestStreamableHTTPTransport_Send(t *testing.T) {
	t.Parallel()
	tr := newTestHTTPTransport(t)
	ctx := context.Background()

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := tr.Send(cancelled, rpcMessage{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Send on a cancelled context = %v", err)
	}
	if err := tr.Send(ctx, func() {}); err == nil || !strings.Contains(err.Error(), "encode frame") {
		t.Errorf("Send of an unencodable value = %v", err)
	}
	// Notifications and replies nobody waits for are dropped.
	if err := tr.Send(ctx, rpcMessage{JSONRPC: "2.0", Method: "notifications/progress"}); err != nil {
		t.Errorf("Send of a notification = %v, want it dropped", err)
	}
	if err := tr.Send(ctx, rpcMessage{JSONRPC: "2.0", ID: json.RawMessage(`"h999"`), Result: json.RawMessage(`{}`)}); err != nil {
		t.Errorf("Send of an orphan reply = %v, want it dropped", err)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Send(ctx, rpcMessage{}); err == nil || !strings.Contains(err.Error(), "transport closed") {
		t.Errorf("Send after Close = %v", err)
	}
}

func TestStreamableHTTPTransport_ListenerFailureEndsRecv(t *testing.T) {
	t.Parallel()
	tr := newTestHTTPTransport(t)
	// The listener dies under the server: Recv reports the end of input
	// instead of blocking forever.
	_ = tr.ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tr.Recv(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("Recv after the listener failed = %v, want io.EOF", err)
	}
}
