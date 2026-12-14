package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// NewStreamableHTTPTransport returns a Transport that runs an HTTP
// server bound to addr and speaks the MCP Streamable HTTP transport on a
// single endpoint, POST /. Each request is its own POST and gets its
// JSON-RPC response as an application/json body.
//
// A request of the stateless revision carries the MCP-Protocol-Version,
// Mcp-Method and (for tools/call) Mcp-Name headers, which must match the
// body; a mismatch is answered with 400 and a HeaderMismatch error. An
// unsupported protocol version is answered with 400, an unknown method
// with 404. Mcp-Session-Id is ignored for these requests.
//
// Clients of handshake-based revisions are served as before: the server
// assigns a session id on the response to initialize, and later requests
// must echo it in Mcp-Session-Id. DELETE ends that session. GET is
// answered with 405: the server pushes nothing outside a response.
//
// Any number of clients can use the transport at once, and they may
// reuse each other's JSON-RPC ids: the transport gives every request an
// id of its own on the way in and restores the client's on the way out.
// A client that disconnects before its response cancels the request.
//
// Requests whose Origin header is not a loopback origin are rejected with
// 403, as protection against DNS rebinding.
//
// Close shuts the HTTP server down. Idempotent.
func NewStreamableHTTPTransport(addr string) Transport {
	return newStreamableHTTPTransport(addr)
}

func newStreamableHTTPTransport(addr string) *streamableHTTPTransport {
	t := &streamableHTTPTransport{
		incoming: make(chan httpRequest),
		pending:  make(map[string]*httpRequest),
		done:     make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", t.handle)
	t.srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	t.startErr = make(chan error, 1)
	t.listen()
	return t
}

// httpRequest carries one POST body to Recv and provides a one-shot
// reply channel back to the HTTP handler. id is the transport's own
// JSON-RPC id for the request, used to correlate the eventual Send.
type httpRequest struct {
	id    string
	body  []byte
	reply chan []byte // send the JSON-RPC reply bytes here, or close to abandon
	ctx   context.Context
}

type streamableHTTPTransport struct {
	srv      *http.Server
	ln       net.Listener
	addr     string
	startErr chan error

	seq atomic.Int64 // numbers the transport's own request ids

	mu        sync.Mutex
	sessionID string // legacy session, assigned on the response to `initialize`
	// pending maps a request's transport id (its raw JSON bytes, as a
	// string) to the in-flight request awaiting a reply.
	pending map[string]*httpRequest

	incoming chan httpRequest

	closeOnce sync.Once
	done      chan struct{}
}

func (t *streamableHTTPTransport) listen() {
	ln, err := net.Listen("tcp", t.srv.Addr)
	if err != nil {
		t.startErr <- err
		close(t.startErr)
		t.closeOnce.Do(func() { close(t.done) })
		return
	}
	t.ln = ln
	t.addr = ln.Addr().String()
	close(t.startErr)
	go func() {
		err := t.srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.closeOnce.Do(func() { close(t.done) })
		}
	}()
}

// originAllowed implements the spec's DNS-rebinding protection: a browser
// includes an Origin header on cross-site fetches, so a request whose
// Origin resolves to anything other than loopback is rejected. Requests
// with no Origin (ordinary non-browser MCP clients) are allowed.
func originAllowed(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// Addr returns the bound network address. Useful in tests passing ":0".
func (t *streamableHTTPTransport) Addr() string { return t.addr }

// StartError returns the listener bind error, if any.
func (t *streamableHTTPTransport) StartError() error {
	select {
	case err := <-t.startErr:
		return err
	default:
		return nil
	}
}

func (t *streamableHTTPTransport) handle(w http.ResponseWriter, r *http.Request) {
	if !originAllowed(r) {
		writeRPCError(w, http.StatusForbidden, nil, ErrCodeInvalidRequest, "forbidden origin")
		return
	}
	switch r.Method {
	case http.MethodPost:
		t.handlePost(w, r)
	case http.MethodDelete:
		// Ends a legacy session; the next initialize starts a new one.
		sid := r.Header.Get("Mcp-Session-Id")
		t.mu.Lock()
		if sid != "" && sid == t.sessionID {
			t.sessionID = ""
		}
		t.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// writeRPCError answers with a JSON-RPC error body and the given status.
func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorReply(id, code, message, ""))
}

// postMessage is the part of a POSTed JSON-RPC message the transport
// reads for routing and header validation.
type postMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name string                     `json:"name"`
		URI  string                     `json:"uri"`
		Meta map[string]json.RawMessage `json:"_meta"`
	} `json:"params"`
}

// checkHeaders validates the headers of a stateless-revision request
// against its body. It returns the error code and message to answer
// with, or 0 when the request is valid.
func checkHeaders(r *http.Request, msg postMessage, version string) (int, string) {
	if hv := r.Header.Get("MCP-Protocol-Version"); hv != version {
		if hv == "" {
			return ErrCodeHeaderMismatch, "Header mismatch: MCP-Protocol-Version header is required"
		}
		return ErrCodeHeaderMismatch, fmt.Sprintf("Header mismatch: MCP-Protocol-Version header value %q does not match body value %q", hv, version)
	}
	if hm := r.Header.Get("Mcp-Method"); hm != msg.Method {
		if hm == "" {
			return ErrCodeHeaderMismatch, "Header mismatch: Mcp-Method header is required"
		}
		return ErrCodeHeaderMismatch, fmt.Sprintf("Header mismatch: Mcp-Method header value %q does not match body value %q", hm, msg.Method)
	}
	var want string
	switch msg.Method {
	case MethodToolsCall, "prompts/get":
		want = msg.Params.Name
	case "resources/read":
		want = msg.Params.URI
	default:
		return 0, ""
	}
	raw := r.Header.Get("Mcp-Name")
	if raw == "" {
		return ErrCodeHeaderMismatch, "Header mismatch: Mcp-Name header is required"
	}
	got, err := decodeHeaderValue(raw)
	if err != nil {
		return ErrCodeHeaderMismatch, "Header mismatch: Mcp-Name header value is malformed"
	}
	if got != want {
		return ErrCodeHeaderMismatch, fmt.Sprintf("Header mismatch: Mcp-Name header value %q does not match body value %q", got, want)
	}
	return 0, ""
}

// statusFor returns the HTTP status for a stateless-revision reply.
func statusFor(reply []byte) int {
	var probe struct {
		Error *RPCError `json:"error"`
	}
	if json.Unmarshal(reply, &probe) != nil || probe.Error == nil {
		return http.StatusOK
	}
	switch probe.Error.Code {
	case ErrCodeHeaderMismatch, ErrCodeMissingClientCapability, ErrCodeUnsupportedVersion:
		return http.StatusBadRequest
	case ErrCodeMethodNotFound:
		return http.StatusNotFound
	}
	return http.StatusOK
}

func (t *streamableHTTPTransport) handlePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxMessageBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	defer func() { _ = r.Body.Close() }()

	var msg postMessage
	if json.Unmarshal(body, &msg) != nil {
		writeRPCError(w, http.StatusBadRequest, nil, ErrCodeParseError, "parse error")
		return
	}
	isNotification := len(msg.ID) == 0

	var version string
	if raw, ok := msg.Params.Meta[metaProtocolVersion]; ok {
		_ = json.Unmarshal(raw, &version)
	}
	modern := version != ""
	if modern && !isNotification {
		if code, text := checkHeaders(r, msg, version); code != 0 {
			writeRPCError(w, http.StatusBadRequest, msg.ID, code, text)
			return
		}
		var caps map[string]json.RawMessage
		if raw, ok := msg.Params.Meta[metaClientCapabilities]; !ok || json.Unmarshal(raw, &caps) != nil || caps == nil {
			writeRPCError(w, http.StatusBadRequest, msg.ID, ErrCodeInvalidParams, "_meta."+metaClientCapabilities+" must be an object")
			return
		}
	}
	if !modern {
		if hv := r.Header.Get("MCP-Protocol-Version"); isModernVersion(hv) {
			writeRPCError(w, http.StatusBadRequest, msg.ID, ErrCodeHeaderMismatch,
				"Header mismatch: MCP-Protocol-Version header names "+hv+" but the body has no _meta."+metaProtocolVersion)
			return
		}
		// A legacy session, once assigned, must be echoed by every
		// request but initialize.
		t.mu.Lock()
		have := t.sessionID
		t.mu.Unlock()
		if have != "" && msg.Method != MethodInitialize && r.Header.Get("Mcp-Session-Id") != have {
			http.Error(w, "missing or unknown session id", http.StatusNotFound)
			return
		}
	}

	if isNotification {
		if msg.Method == MethodCancelled {
			// Over HTTP a client cancels by closing its request; a
			// cancellation naming its own ids cannot be mapped to ours.
			w.WriteHeader(http.StatusAccepted)
			return
		}
		select {
		case t.incoming <- httpRequest{body: body, ctx: r.Context()}:
			w.WriteHeader(http.StatusAccepted)
		case <-t.done:
			http.Error(w, "transport closed", http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
		return
	}

	// Give the request an id of the transport's own, so clients that
	// number their requests alike cannot collide.
	internal := strconv.Quote("h" + strconv.FormatInt(t.seq.Add(1), 10))
	rewritten, err := replaceID(body, json.RawMessage(internal))
	if err != nil {
		writeRPCError(w, http.StatusBadRequest, nil, ErrCodeInvalidRequest, "invalid request")
		return
	}
	req := httpRequest{id: internal, body: rewritten, reply: make(chan []byte, 1), ctx: r.Context()}
	t.mu.Lock()
	t.pending[internal] = &req
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.pending, internal)
		t.mu.Unlock()
	}()

	select {
	case t.incoming <- req:
	case <-t.done:
		http.Error(w, "transport closed", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}

	select {
	case reply, ok := <-req.reply:
		if !ok {
			http.Error(w, "no reply", http.StatusInternalServerError)
			return
		}
		reply, err = replaceID(reply, msg.ID)
		if err != nil {
			http.Error(w, "encode reply", http.StatusInternalServerError)
			return
		}
		status := http.StatusOK
		if modern {
			status = statusFor(reply)
		}
		if !modern && msg.Method == MethodInitialize {
			t.mu.Lock()
			if t.sessionID == "" {
				t.sessionID = newSessionID()
			}
			id := t.sessionID
			t.mu.Unlock()
			w.Header().Set("Mcp-Session-Id", id)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(reply)
	case <-t.done:
		http.Error(w, "transport closed", http.StatusServiceUnavailable)
	case <-r.Context().Done():
		// The client went away: tell the server to stop working on it.
		t.cancel(internal)
	}
}

// cancel hands the server a notifications/cancelled for the request
// with the given transport id, without blocking the caller.
func (t *streamableHTTPTransport) cancel(id string) {
	frame, err := json.Marshal(rpcMessage{
		JSONRPC: "2.0",
		Method:  MethodCancelled,
		Params:  json.RawMessage(`{"requestId":` + id + `,"reason":"client disconnected"}`),
	})
	if err != nil {
		return
	}
	go func() {
		select {
		case t.incoming <- httpRequest{body: frame, ctx: context.Background()}:
		case <-t.done:
		case <-time.After(5 * time.Second):
		}
	}()
}

// replaceID returns the JSON-RPC message in body with its id set to id.
func replaceID(body []byte, id json.RawMessage) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	m["id"] = id
	return json.Marshal(m)
}

// Recv pops the next POST body off the queue. Returns io.EOF on close.
func (t *streamableHTTPTransport) Recv(ctx context.Context) ([]byte, error) {
	select {
	case req := <-t.incoming:
		return req.body, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.done:
		// Drain any in-flight request first.
		select {
		case req := <-t.incoming:
			return req.body, nil
		default:
		}
		return nil, io.EOF
	}
}

// Send routes msg back to the pending POST handler whose request id
// matches the id of the message being sent. Messages for unknown ids
// (notifications, replies to requests whose client gave up) are dropped.
func (t *streamableHTTPTransport) Send(ctx context.Context, msg any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-t.done:
		return errors.New("mcp: transport closed")
	default:
	}
	buf, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("mcp: encode frame: %w", err)
	}
	buf = bytes.TrimSpace(buf)

	var idHolder struct {
		ID json.RawMessage `json:"id,omitempty"`
	}
	_ = json.Unmarshal(buf, &idHolder)
	key := string(idHolder.ID)

	t.mu.Lock()
	req := t.pending[key]
	if req != nil {
		delete(t.pending, key)
	}
	t.mu.Unlock()
	if key == "" || req == nil {
		return nil
	}
	select {
	case req.reply <- buf:
		return nil
	case <-req.ctx.Done():
		return req.ctx.Err()
	case <-t.done:
		return errors.New("mcp: transport closed")
	}
}

// Close shuts the HTTP server down and unblocks any in-flight
// handlers. Idempotent.
func (t *streamableHTTPTransport) Close() error {
	var err error
	t.closeOnce.Do(func() {
		close(t.done)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = t.srv.Shutdown(ctx)
	})
	return err
}
