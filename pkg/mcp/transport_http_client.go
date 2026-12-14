package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// NewStreamableHTTPClientTransport dials an MCP Streamable HTTP server at
// rawURL and returns a client-side Transport. It is the counterpart to
// NewStreamableHTTPTransport (the server): each outbound frame is POSTed
// to the endpoint, and the JSON-RPC reply body (JSON or an SSE stream)
// is queued for the next Recv.
//
// A request of the stateless revision is sent with the MCP-Protocol-Version,
// Mcp-Method and Mcp-Name headers taken from its body, and with an
// Mcp-Param-{Name} header for every tool argument the tool's input schema
// marks with x-mcp-header. Tools whose x-mcp-header annotations are invalid
// are left out of tools/list results.
//
// After an initialize handshake with a server of a handshake-based
// revision, the transport echoes the Mcp-Session-Id the server assigned
// and sends the negotiated MCP-Protocol-Version.
//
// An error status whose body is a JSON-RPC error is delivered as that
// error, so the caller sees the server's code (for example an
// unsupported protocol version); any other error status fails the Send.
//
// rawURL must be an absolute http or https URL. opts tune the underlying
// *http.Client.
func NewStreamableHTTPClientTransport(rawURL string, opts ...HTTPClientOption) (Transport, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("mcp: parse url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("mcp: url scheme must be http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("mcp: url has no host: %q", rawURL)
	}
	t := &httpClientTransport{
		url:    rawURL,
		client: &http.Client{Timeout: 60 * time.Second},
		// The Client's dispatch loop drains this continuously, so the
		// buffer only needs to absorb bursts of concurrent replies. With
		// more than maxBufferedReplies replies arriving before the loop
		// drains, Send applies backpressure (it blocks, with ctx/done as
		// escapes) rather than dropping a frame.
		replies:      make(chan []byte, maxBufferedReplies),
		done:         make(chan struct{}),
		paramHeaders: map[string][]paramHeader{},
	}
	for _, opt := range opts {
		opt(t)
	}
	return t, nil
}

// maxBufferedReplies bounds how many replies can be queued for Recv
// before Send applies backpressure. Sized comfortably above the Server's
// own dispatch concurrency (64) so a burst of concurrent calls never
// stalls a Send in practice.
const maxBufferedReplies = 64

// HTTPClientOption configures NewStreamableHTTPClientTransport.
type HTTPClientOption func(*httpClientTransport)

// WithHTTPClient overrides the *http.Client used for requests (custom
// timeout, proxy, TLS, or a test transport).
func WithHTTPClient(c *http.Client) HTTPClientOption {
	return func(t *httpClientTransport) {
		if c != nil {
			t.client = c
		}
	}
}

// httpClientTransport implements Transport against a remote Streamable
// HTTP MCP server. Send performs the POST synchronously and enqueues the
// reply body (if any); Recv pops the next queued reply. Because the
// galdor Client correlates replies by JSON-RPC id, the queue order does
// not need to match request order.
type httpClientTransport struct {
	url    string
	client *http.Client

	mu            sync.Mutex
	sessionID     string // legacy session, learned from the initialize response
	legacyVersion string // legacy revision negotiated by initialize
	// paramHeaders maps a tool name to the arguments mirrored into
	// Mcp-Param headers, learned from tools/list results.
	paramHeaders map[string][]paramHeader

	replies   chan []byte
	closeOnce sync.Once
	done      chan struct{}
}

// setLegacyVersion records the revision an initialize handshake
// negotiated, sent from then on in MCP-Protocol-Version.
func (t *httpClientTransport) setLegacyVersion(v string) {
	t.mu.Lock()
	t.legacyVersion = v
	t.mu.Unlock()
}

// outMessage is the part of an outgoing message the transport reads to
// build headers.
type outMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name      string                     `json:"name"`
		URI       string                     `json:"uri"`
		Arguments json.RawMessage            `json:"arguments"`
		Meta      map[string]json.RawMessage `json:"_meta"`
	} `json:"params"`
}

// setHeaders adds the MCP headers for an outgoing message.
func (t *httpClientTransport) setHeaders(h http.Header, msg outMessage) {
	var version string
	if raw, ok := msg.Params.Meta[metaProtocolVersion]; ok {
		_ = json.Unmarshal(raw, &version)
	}
	t.mu.Lock()
	sid, legacy := t.sessionID, t.legacyVersion
	params := t.paramHeaders[msg.Params.Name]
	t.mu.Unlock()
	if version == "" {
		if legacy != "" {
			h.Set("MCP-Protocol-Version", legacy)
		}
		if sid != "" {
			h.Set("Mcp-Session-Id", sid)
		}
		return
	}
	h.Set("MCP-Protocol-Version", version)
	if msg.Method != "" {
		h.Set("Mcp-Method", msg.Method)
	}
	switch msg.Method {
	case MethodToolsCall, "prompts/get":
		h.Set("Mcp-Name", encodeHeaderValue(msg.Params.Name))
	case "resources/read":
		h.Set("Mcp-Name", encodeHeaderValue(msg.Params.URI))
	}
	if msg.Method == MethodToolsCall {
		for _, p := range params {
			if v, ok := p.value(msg.Params.Arguments); ok {
				h.Set("Mcp-Param-"+p.name, encodeHeaderValue(v))
			}
		}
	}
}

// Send marshals msg, POSTs it, and queues the JSON-RPC reply for Recv. A
// notification (no reply body / 202 Accepted) enqueues nothing, so the
// receive loop never sees a spurious frame.
func (t *httpClientTransport) Send(ctx context.Context, msg any) error {
	select {
	case <-t.done:
		return fmt.Errorf("mcp: transport closed")
	default:
	}

	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("mcp: marshal request: %w", err)
	}
	var out outMessage
	_ = json.Unmarshal(body, &out)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	t.setHeaders(req.Header, out)

	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	// Capture the legacy session id minted on the initialize response so
	// later requests echo it.
	if got := resp.Header.Get("Mcp-Session-Id"); got != "" && out.Method == MethodInitialize {
		t.mu.Lock()
		t.sessionID = got
		t.mu.Unlock()
	}

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxMessageBytes))
	bodies := normalizeReplyBodies(raw)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if !allRPCErrors(bodies) {
			text := strings.TrimSpace(string(raw))
			if text == "" {
				text = resp.Status
			}
			return fmt.Errorf("mcp: server returned HTTP %d: %s", resp.StatusCode, text)
		}
	}

	// Every event in the body goes to the dispatch loop, in order. A
	// server may put notifications ahead of the reply on the request's
	// stream — a tool reporting progress does.
	for _, reply := range bodies {
		if len(reply) == 0 {
			continue
		}
		reply = t.inspectReply(reply, out)
		select {
		case t.replies <- reply:
		case <-t.done:
			return fmt.Errorf("mcp: transport closed")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// allRPCErrors reports whether every body is a JSON-RPC error response.
func allRPCErrors(bodies [][]byte) bool {
	if len(bodies) == 0 {
		return false
	}
	for _, b := range bodies {
		var m struct {
			JSONRPC string    `json:"jsonrpc"`
			Error   *RPCError `json:"error"`
		}
		if json.Unmarshal(b, &m) != nil || m.JSONRPC != "2.0" || m.Error == nil {
			return false
		}
	}
	return true
}

// inspectReply adjusts one reply before it is queued. An error response
// without an id answers the request just sent, so it gets that request's
// id. A tools/list result has its tools with invalid x-mcp-header
// annotations removed, and the valid annotations are recorded.
func (t *httpClientTransport) inspectReply(reply []byte, sent outMessage) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(reply, &m) != nil {
		return reply
	}
	if _, isNote := m["method"]; isNote {
		return reply
	}
	changed := false
	if id, ok := m["id"]; (!ok || string(id) == "null") && len(sent.ID) > 0 {
		if _, isErr := m["error"]; isErr {
			m["id"] = sent.ID
			changed = true
		}
	}
	if sent.Method == MethodToolsList {
		if res, ok := m["result"]; ok {
			if filtered, ok := t.filterTools(res); ok {
				m["result"] = filtered
				changed = true
			}
		}
	}
	if !changed {
		return reply
	}
	out, err := json.Marshal(m)
	if err != nil {
		return reply
	}
	return out
}

// filterTools drops tools whose x-mcp-header annotations are invalid
// from a tools/list result and records the headers of the others. It
// reports whether the result changed.
func (t *httpClientTransport) filterTools(result json.RawMessage) (json.RawMessage, bool) {
	var res map[string]json.RawMessage
	if json.Unmarshal(result, &res) != nil {
		return nil, false
	}
	var tools []json.RawMessage
	if json.Unmarshal(res["tools"], &tools) != nil {
		return nil, false
	}
	kept := make([]json.RawMessage, 0, len(tools))
	t.mu.Lock()
	for _, raw := range tools {
		var def struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		}
		if json.Unmarshal(raw, &def) != nil {
			continue
		}
		params, err := paramHeaders(def.InputSchema)
		if err != nil {
			delete(t.paramHeaders, def.Name)
			continue
		}
		if len(params) > 0 {
			t.paramHeaders[def.Name] = params
		} else {
			delete(t.paramHeaders, def.Name)
		}
		kept = append(kept, raw)
	}
	t.mu.Unlock()
	if len(kept) == len(tools) {
		return nil, false
	}
	b, err := json.Marshal(kept)
	if err != nil {
		return nil, false
	}
	res["tools"] = b
	out, err := json.Marshal(res)
	if err != nil {
		return nil, false
	}
	return out, true
}

// Recv returns the next queued JSON-RPC reply, or io.EOF once the
// transport is closed and the queue is drained.
func (t *httpClientTransport) Recv(ctx context.Context) ([]byte, error) {
	select {
	case b := <-t.replies:
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.done:
		// Drain anything already queued before reporting EOF.
		select {
		case b := <-t.replies:
			return b, nil
		default:
			return nil, io.EOF
		}
	}
}

// Close releases the transport. Idempotent.
func (t *httpClientTransport) Close() error {
	t.closeOnce.Do(func() { close(t.done) })
	return nil
}

// normalizeReplyBody unwraps a Server-Sent Events frame when a server
// chose to wrap its JSON-RPC reply in one.
//
// The framing is recognised anywhere in the body rather than only at its
// start. Servers routinely put an "event: message" line ahead of the
// payload.
func normalizeReplyBody(raw []byte) []byte {
	bodies := normalizeReplyBodies(raw)
	if len(bodies) == 0 {
		return nil
	}
	return bodies[0]
}

// normalizeReplyBodies is normalizeReplyBody for every event in the body,
// in order. A bare JSON body is one reply; a frame with several events is
// one payload per event, each the join of its data lines.
func normalizeReplyBodies(raw []byte) [][]byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return [][]byte{trimmed}
	}

	var out [][]byte
	var buf bytes.Buffer
	inEvent := false
	flush := func() {
		if inEvent {
			out = append(out, append([]byte(nil), buf.Bytes()...))
		}
		buf.Reset()
		inEvent = false
	}
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		// A blank line ends the event.
		if len(line) == 0 {
			flush()
			continue
		}
		rest, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			// event:, id:, retry: and comments carry no payload.
			continue
		}
		if inEvent {
			// Successive data lines of one event join with a newline,
			// per the SSE specification.
			buf.WriteByte('\n')
		}
		buf.Write(bytes.TrimSpace(rest))
		inEvent = true
	}
	flush()
	if len(out) == 0 {
		// Not a frame after all: hand back what came in so the caller
		// reports a parse error against the real body.
		return [][]byte{trimmed}
	}
	return out
}
