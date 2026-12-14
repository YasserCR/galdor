package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YasserCR/galdor/internal/jsonschema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// Client speaks MCP to a single remote server. The zero value is not
// usable; call NewClient.
//
// A Client multiplexes outstanding requests over the transport: many
// List / Call calls can be in flight concurrently. Each request gets a
// unique numeric id; the dispatcher routes the matching reply back to
// the awaiting goroutine.
//
// By default every request uses the stateless revision (ProtocolVersion)
// and carries its version, client identity and capabilities in _meta.
// Call Initialize first to detect a server of a handshake-based revision
// and fall back to it.
type Client struct {
	t        Transport
	clientID atomic.Int64
	pending  sync.Map // map[int64]chan rpcMessage

	closeOnce sync.Once
	closed    chan struct{}
	recvErr   atomic.Value // error

	info        ClientInfo
	callTimeout time.Duration

	// srvMu guards the negotiated state below: written by Initialize,
	// read by every request and the accessors, possibly concurrently.
	srvMu        sync.RWMutex
	version      string // protocol version in use
	legacy       bool   // true after an initialize handshake
	serverCap    Capabilities
	serverInf    ServerInfo
	instructions string
}

// ClientOption configures NewClient.
type ClientOption func(*Client)

// WithClientInfo overrides the default name/version sent to the server.
func WithClientInfo(info ClientInfo) ClientOption {
	return func(c *Client) { c.info = info }
}

// WithCallTimeout sets the default per-call timeout applied when the caller's
// context carries no deadline. Without it a stalled server leaves a call
// blocked forever (a plain context.Background() never fires). A value <= 0
// disables the default (calls block until the ctx or the connection ends).
func WithCallTimeout(d time.Duration) ClientOption {
	return func(c *Client) { c.callTimeout = d }
}

// defaultCallTimeout bounds a call whose context has no deadline of its own.
const defaultCallTimeout = 30 * time.Second

// probeTimeout bounds the server/discover probe Initialize sends: a
// server of a handshake-based revision may never answer it.
const probeTimeout = 5 * time.Second

// maxListPages bounds how many pages ListTools follows, so a server that
// keeps returning cursors cannot loop the client forever.
const maxListPages = 100

// ErrInputRequired is returned when a server answers a tool call with a
// request for more input (elicitation, sampling or roots), which this
// client does not provide.
var ErrInputRequired = errors.New("mcp: server requires client input, which this client does not provide")

// NewClient constructs a Client over t. It does NOT block on the
// transport.
//
// The Client starts a goroutine that pumps incoming frames into the
// pending-request map. The goroutine exits when Close is called or
// when Recv returns io.EOF.
func NewClient(t Transport, opts ...ClientOption) *Client {
	c := &Client{
		t:           t,
		closed:      make(chan struct{}),
		info:        ClientInfo{Name: "galdor", Version: "0"},
		callTimeout: defaultCallTimeout,
		version:     ProtocolVersion,
	}
	for _, opt := range opts {
		opt(c)
	}
	go c.dispatchLoop()
	return c
}

// Close shuts down the dispatcher and closes the underlying
// transport. Pending requests are awakened with a context-canceled-
// style error.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.t.Close()
		close(c.closed)
	})
	return err
}

// Initialize finds out which protocol revision the server speaks and
// what it offers. It sends server/discover; a server of the stateless
// revision answers it, and the Client keeps using that revision (or the
// newest one both sides support). A server that answers with anything
// else, or not at all within a few seconds, is taken to be of a
// handshake-based revision: the Client then performs the initialize
// handshake and uses the revision negotiated there for every later
// request.
//
// Calling Initialize is optional against a server known to speak the
// stateless revision.
func (c *Client) Initialize(ctx context.Context) error {
	version, err := c.discover(ctx, ProtocolVersion)
	if err == nil {
		if isModernVersion(version) {
			return nil
		}
		// The server is modern but shares only a handshake-based revision.
		return c.initializeLegacy(ctx, version)
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case ErrCodeUnsupportedVersion:
			var data unsupportedVersionData
			_ = json.Unmarshal(rpcErr.Data, &data)
			v := pickVersion(data.Supported)
			switch {
			case v == "":
				return fmt.Errorf("mcp: server supports protocol versions %v, none of which this client speaks", data.Supported)
			case isModernVersion(v):
				_, derr := c.discover(ctx, v)
				return derr
			default:
				return c.initializeLegacy(ctx, v)
			}
		case ErrCodeHeaderMismatch, ErrCodeMissingClientCapability:
			// A modern server rejecting the probe itself: do not fall back.
			return err
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-c.closed:
		return err
	default:
	}
	return c.initializeLegacy(ctx, LegacyProtocolVersion)
}

// pickVersion returns the newest version in supported that this client
// speaks, or "".
func pickVersion(supported []string) string {
	for _, v := range SupportedProtocolVersions() {
		if slices.Contains(supported, v) {
			return v
		}
	}
	return ""
}

// discover sends server/discover declaring version and records the
// result. It returns the version the Client will use.
func (c *Client) discover(ctx context.Context, version string) (string, error) {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var out struct {
		resultFields
		SupportedVersions []string     `json:"supportedVersions"`
		Capabilities      Capabilities `json:"capabilities"`
		Instructions      string       `json:"instructions"`
	}
	params := requestParams{Meta: c.requestMeta(version)}
	if err := c.callRaw(pctx, MethodDiscover, params, &out); err != nil {
		return "", err
	}
	if err := checkResultType(out.ResultType); err != nil {
		return "", err
	}
	if len(out.SupportedVersions) == 0 {
		return "", errors.New("mcp: server/discover result lists no supported versions")
	}
	use := version
	if !slices.Contains(out.SupportedVersions, version) {
		use = pickVersion(out.SupportedVersions)
		if use == "" {
			return "", fmt.Errorf("mcp: server supports protocol versions %v, none of which this client speaks", out.SupportedVersions)
		}
	}
	c.srvMu.Lock()
	c.version = use
	c.legacy = false
	c.serverCap = out.Capabilities
	c.instructions = out.Instructions
	if info, ok := serverInfoFrom(out.Meta); ok {
		c.serverInf = info
	}
	c.srvMu.Unlock()
	return use, nil
}

// initializeLegacy performs the initialize handshake of a
// handshake-based revision, requesting version.
func (c *Client) initializeLegacy(ctx context.Context, version string) error {
	params := initializeParams{
		ProtocolVersion: version,
		Capabilities:    Capabilities{},
		ClientInfo:      c.info,
	}
	var out initializeResult
	if err := c.callRaw(ctx, MethodInitialize, params, &out); err != nil {
		return err
	}
	if !isLegacyVersion(out.ProtocolVersion) {
		return fmt.Errorf("mcp: server negotiated protocol version %q, which this client does not speak", out.ProtocolVersion)
	}
	c.srvMu.Lock()
	c.version = out.ProtocolVersion
	c.legacy = true
	c.serverCap = out.Capabilities
	c.serverInf = out.ServerInfo
	c.instructions = out.Instructions
	c.srvMu.Unlock()
	if ht, ok := c.t.(*httpClientTransport); ok {
		ht.setLegacyVersion(out.ProtocolVersion)
	}
	// Clients MUST send notifications/initialized after initialize.
	return c.notify(ctx, MethodInitialized, struct{}{})
}

// serverInfoFrom reads the server identity from a result's _meta.
func serverInfoFrom(meta map[string]any) (ServerInfo, bool) {
	raw, ok := meta[metaServerInfo]
	if !ok {
		return ServerInfo{}, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ServerInfo{}, false
	}
	var info ServerInfo
	if json.Unmarshal(b, &info) != nil {
		return ServerInfo{}, false
	}
	return info, true
}

// checkResultType rejects results the client cannot use. An absent
// resultType comes from a server of an earlier revision and means
// complete.
func checkResultType(rt string) error {
	switch rt {
	case "", resultComplete:
		return nil
	case resultInputRequired:
		return ErrInputRequired
	default:
		return fmt.Errorf("mcp: unknown result type %q", rt)
	}
}

// ServerInfo returns the server's identity, as reported by
// server/discover, initialize, or the latest result that carried it.
func (c *Client) ServerInfo() ServerInfo {
	c.srvMu.RLock()
	defer c.srvMu.RUnlock()
	return c.serverInf
}

// ServerCapabilities returns the capabilities the server reported from
// server/discover or initialize. Empty before Initialize.
func (c *Client) ServerCapabilities() Capabilities {
	c.srvMu.RLock()
	defer c.srvMu.RUnlock()
	return c.serverCap
}

// Instructions returns the server's guidance about itself and its tools,
// as reported by server/discover or initialize.
func (c *Client) Instructions() string {
	c.srvMu.RLock()
	defer c.srvMu.RUnlock()
	return c.instructions
}

// ProtocolVersion returns the protocol version the Client uses for its
// requests: ProtocolVersion until Initialize negotiates another.
func (c *Client) ProtocolVersion() string {
	c.srvMu.RLock()
	defer c.srvMu.RUnlock()
	return c.version
}

// requestMeta returns the _meta a stateless-revision request carries.
func (c *Client) requestMeta(version string) map[string]any {
	return map[string]any{
		metaProtocolVersion:    version,
		metaClientInfo:         c.info,
		metaClientCapabilities: map[string]any{},
	}
}

// meta returns the _meta for the next request: nil after a legacy
// handshake.
func (c *Client) meta() map[string]any {
	c.srvMu.RLock()
	version, legacy := c.version, c.legacy
	c.srvMu.RUnlock()
	if legacy {
		return nil
	}
	return c.requestMeta(version)
}

// noteServerInfo records the server identity carried by a result.
func (c *Client) noteServerInfo(meta map[string]any) {
	if info, ok := serverInfoFrom(meta); ok {
		c.srvMu.Lock()
		c.serverInf = info
		c.srvMu.Unlock()
	}
}

// ListTools fetches the tool catalog from the server, following
// pagination cursors.
func (c *Client) ListTools(ctx context.Context) ([]ToolDef, error) {
	var all []ToolDef
	cursor := ""
	seen := map[string]bool{}
	for range maxListPages {
		var out toolsListResult
		params := toolsListParams{requestParams: requestParams{Meta: c.meta()}, Cursor: cursor}
		if err := c.callRaw(ctx, MethodToolsList, params, &out); err != nil {
			return nil, err
		}
		if err := checkResultType(out.ResultType); err != nil {
			return nil, err
		}
		c.noteServerInfo(out.Meta)
		all = append(all, out.Tools...)
		if out.NextCursor == "" {
			return all, nil
		}
		if seen[out.NextCursor] {
			return nil, fmt.Errorf("mcp: tools/list returned cursor %q twice", out.NextCursor)
		}
		seen[out.NextCursor] = true
		cursor = out.NextCursor
	}
	return nil, fmt.Errorf("mcp: tools/list did not finish within %d pages", maxListPages)
}

// CallToolResult invokes a remote tool and returns its full result. A
// tool that ran and failed is not an error here: the result has IsError
// set and its content describes the failure.
func (c *Client) CallToolResult(ctx context.Context, name string, args json.RawMessage) (*ToolResult, error) {
	params := toolsCallParams{requestParams: requestParams{Meta: c.meta()}, Name: name, Arguments: args}
	var out toolsCallResult
	if err := c.callRaw(ctx, MethodToolsCall, params, &out); err != nil {
		return nil, err
	}
	if err := checkResultType(out.ResultType); err != nil {
		return nil, err
	}
	c.noteServerInfo(out.Meta)
	return &ToolResult{
		Content:           out.Content,
		StructuredContent: out.StructuredContent,
		IsError:           out.IsError,
		Meta:              out.Meta,
	}, nil
}

// CallTool invokes a remote tool with the given JSON arguments and
// returns the text content of the reply, or its structured content when
// the reply has no text.
//
// When the server marks the result as `isError`, the text content is
// returned as the error message so callers see what went wrong.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	res, err := c.CallToolResult(ctx, name, args)
	if err != nil {
		return "", err
	}
	text := res.Text()
	if text == "" && len(res.StructuredContent) > 0 {
		text = string(res.StructuredContent)
	}
	if res.IsError {
		if text == "" {
			text = "(server returned isError with no text content)"
		}
		return text, fmt.Errorf("mcp: tool %q returned error: %s", name, text)
	}
	return text, nil
}

// AsRegistry converts every tool advertised by the server into a
// galdor tool.AnyTool and returns a Registry holding them. The
// caller can pass that Registry straight to pkg/agent.Config.Tools.
//
// Each adapter tool's ExecuteJSON proxies to the server, so invocations
// flow over the transport transparently.
func (c *Client) AsRegistry(ctx context.Context) (*tool.Registry, error) {
	defs, err := c.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	tools := make([]tool.AnyTool, 0, len(defs))
	for _, d := range defs {
		schema, err := jsonschema.FromRaw(d.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("mcp: parse schema for %q: %w", d.Name, err)
		}
		tools = append(tools, &mcpTool{
			client:      c,
			name:        d.Name,
			description: d.Description,
			schema:      schema,
		})
	}
	return tool.NewRegistry(tools...)
}

// mcpTool is the tool.AnyTool adapter wrapping a remote MCP tool.
// Implements only the type-erased interface; users that need
// generics-typed access can wrap mcpTool in their own struct.
type mcpTool struct {
	client      *Client
	name        string
	description string
	schema      *jsonschema.Schema
}

func (t *mcpTool) Name() string               { return t.name }
func (t *mcpTool) Description() string        { return t.description }
func (t *mcpTool) Schema() *jsonschema.Schema { return t.schema }

// ExecuteJSON calls the remote tool. It returns the tool's structured
// content when there is any. Otherwise it returns the text itself when
// the text is a JSON object or array, as servers that answer in JSON
// send it, and any other text wrapped as {"text": ...}, so downstream
// consumers always get valid JSON.
func (t *mcpTool) ExecuteJSON(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	res, err := t.client.CallToolResult(ctx, t.name, input)
	if err != nil {
		return nil, err
	}
	text := res.Text()
	if res.IsError {
		if text == "" {
			text = "(server returned isError with no text content)"
		}
		return nil, fmt.Errorf("mcp: tool %q returned error: %s", t.name, text)
	}
	if len(res.StructuredContent) > 0 {
		return res.StructuredContent, nil
	}
	if raw, ok := jsonContainer(text); ok {
		return raw, nil
	}
	return json.Marshal(map[string]string{"text": text})
}

// jsonContainer returns text, trimmed, when it is one JSON object or
// array. Scalars stay wrapped: "42" or "true" as a tool's whole reply is
// more likely prose than data.
func jsonContainer(text string) (json.RawMessage, bool) {
	t := strings.TrimSpace(text)
	if t == "" || (t[0] != '{' && t[0] != '[') || !json.Valid([]byte(t)) {
		return nil, false
	}
	return json.RawMessage(t), true
}

// concatText joins all "text" parts with newlines.
func concatText(parts []ContentPart) string {
	var texts []string
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// ----------- request plumbing -----------

// callRaw sends a request and blocks until the matching reply arrives
// or ctx is cancelled. On cancellation over a transport other than
// Streamable HTTP, it tells the server with notifications/cancelled;
// over HTTP, abandoning the request is the cancellation.
func (c *Client) callRaw(ctx context.Context, method string, params, out any) error {
	// Apply the default timeout when the caller's ctx has no deadline, so a
	// stalled server can't block the call forever.
	if c.callTimeout > 0 {
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, c.callTimeout)
			defer cancel()
		}
	}
	id := c.clientID.Add(1)
	idBytes, _ := json.Marshal(id)
	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("mcp: encode params: %w", err)
	}
	req := rpcMessage{
		JSONRPC: "2.0",
		ID:      idBytes,
		Method:  method,
		Params:  rawParams,
	}
	ch := make(chan rpcMessage, 1)
	c.pending.Store(id, ch)
	defer c.pending.Delete(id)

	if err := c.t.Send(ctx, req); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		if _, isHTTP := c.t.(*httpClientTransport); !isHTTP {
			// Best effort, on a fresh context: ours is already done.
			nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_ = c.notify(nctx, MethodCancelled, cancelledParams{RequestID: idBytes, Reason: ctx.Err().Error()})
			cancel()
		}
		return ctx.Err()
	case <-c.closed:
		if e, ok := c.recvErr.Load().(error); ok && e != nil {
			return fmt.Errorf("mcp: connection closed: %w", e)
		}
		return errors.New("mcp: connection closed")
	case msg := <-ch:
		if msg.Error != nil {
			return msg.Error
		}
		if out == nil || len(msg.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(msg.Result, out); err != nil {
			return fmt.Errorf("mcp: decode %s result: %w", method, err)
		}
		return nil
	}
}

// notify sends a request with no id (notification per JSON-RPC) and
// returns immediately. Notifications never have replies.
func (c *Client) notify(ctx context.Context, method string, params any) error {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("mcp: encode params: %w", err)
	}
	return c.t.Send(ctx, rpcMessage{JSONRPC: "2.0", Method: method, Params: rawParams})
}

// dispatchLoop pumps incoming frames into the pending-request map.
// Notifications and orphan replies are dropped.
func (c *Client) dispatchLoop() {
	for {
		select {
		case <-c.closed:
			return
		default:
		}
		frame, err := c.t.Recv(context.Background())
		if err != nil {
			c.recvErr.Store(err)
			c.closeOnce.Do(func() { close(c.closed); _ = c.t.Close() })
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal(frame, &msg); err != nil {
			// Malformed frame — drop and keep going. The server is
			// allowed to send notifications we don't recognize.
			continue
		}
		if msg.Method != "" {
			// A frame carrying a method is a server-INITIATED request or
			// notification, never a reply to one of our calls. Routing it
			// to pending would mis-correlate it: both sides number ids
			// from 1, so a server ping with id 1 would be handed to our
			// pending request 1 and consumed as its (empty) result.
			continue
		}
		if len(msg.ID) == 0 {
			continue // a reply must carry the id of the request it answers
		}
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			continue
		}
		if chAny, ok := c.pending.LoadAndDelete(id); ok {
			chAny.(chan rpcMessage) <- msg
		}
	}
}
