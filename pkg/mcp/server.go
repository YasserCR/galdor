package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/YasserCR/galdor/pkg/tool"
)

// Server exposes a tool.Registry over the MCP wire. It serves one
// transport at a time; the Streamable HTTP transport carries any number
// of clients through it, the stdio transport one.
//
// The server is dual-era. A request that carries the stateless
// revision's _meta (protocol version, client capabilities) is served on
// its own, with no prior handshake. A client of a handshake-based
// revision that opens with initialize is served under the revision the
// two negotiate.
//
// Set the exported fields before calling Serve.
type Server struct {
	reg  *tool.Registry
	info ServerInfo

	// Strict, when true, rejects requests from handshake-based clients
	// that arrive before the initialize handshake completes. Requests
	// that carry the stateless revision's _meta are never affected.
	Strict bool

	// Instructions is natural-language guidance about the server and its
	// tools, returned by server/discover and initialize.
	Instructions string

	// DescribeTool, when set, is called for each tool listed so it can
	// fill the parts of the MCP description a tool.AnyTool does not
	// carry: Title, Annotations, OutputSchema, Icons. Name and
	// InputSchema should be left as they are.
	DescribeTool func(t tool.AnyTool, def *ToolDef)

	// ToolsTTL is how long a client may cache the tool list. Zero means
	// the list should be considered stale at once.
	ToolsTTL time.Duration
}

// NewServer constructs a Server backed by reg. info identifies the
// server to clients.
func NewServer(reg *tool.Registry, info ServerInfo) *Server {
	if info.Name == "" {
		info.Name = "galdor-mcp"
	}
	if info.Version == "" {
		info.Version = "0"
	}
	return &Server{reg: reg, info: info}
}

// Serve handles MCP frames over t until ctx is cancelled, t reports
// io.EOF, or a fatal transport error occurs. Returns nil on clean
// shutdown, the transport error otherwise.
//
// Concurrency: requests are dispatched in goroutines so a slow tool
// doesn't block the receive loop. Send is synchronized inside the
// Transport, so concurrent replies stay frame-aligned. A
// notifications/cancelled naming an in-flight request cancels its
// context, and no reply is sent for it.
func (s *Server) Serve(ctx context.Context, t Transport) error {
	defer func() { _ = t.Close() }()

	var (
		mu          sync.Mutex
		initialized bool
		wg          sync.WaitGroup
		inflight    = map[string]context.CancelFunc{}
	)
	// Bound concurrent in-flight dispatches so a peer can't flood the
	// server into spawning unbounded goroutines. A full semaphore applies
	// backpressure: the loop blocks before reading the next frame.
	sem := make(chan struct{}, maxConcurrentDispatch)

	for {
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return nil
		}
		frame, err := t.Recv(ctx)
		if errors.Is(err, io.EOF) {
			wg.Wait()
			// A listener that failed to bind closes immediately, surfacing
			// here as EOF; report the real bind error instead of a silent
			// clean exit.
			return startError(t)
		}
		if err != nil {
			wg.Wait()
			return err
		}
		var msg rpcMessage
		if err := json.Unmarshal(frame, &msg); err != nil {
			// Per JSON-RPC: malformed frames should get a parse-error
			// reply when they look like requests. We can't recover an
			// id from an unparseable frame, so reply with id=null.
			_ = t.Send(ctx, errorReply(nil, ErrCodeParseError, "parse error", err.Error()))
			continue
		}
		// Notifications don't get replies; just route by method.
		if len(msg.ID) == 0 {
			switch msg.Method {
			case MethodInitialized:
				mu.Lock()
				initialized = true
				mu.Unlock()
			case MethodCancelled:
				var p cancelledParams
				if json.Unmarshal(msg.Params, &p) == nil && len(p.RequestID) > 0 {
					mu.Lock()
					if cancel, ok := inflight[string(p.RequestID)]; ok {
						cancel()
					}
					mu.Unlock()
				}
			}
			continue
		}

		mu.Lock()
		isInit := initialized
		mu.Unlock()
		if s.Strict && !isInit && msg.Method != MethodInitialize && requestVersion(msg.Params) == "" {
			_ = t.Send(ctx, errorReply(msg.ID, ErrCodeInvalidRequest, "server not initialized", "send initialize first"))
			continue
		}

		// Acquire a dispatch slot (blocks when maxConcurrentDispatch are
		// already running — backpressure rather than unbounded growth).
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil
		}
		reqCtx, cancel := context.WithCancel(ctx)
		key := string(msg.ID)
		mu.Lock()
		inflight[key] = cancel
		mu.Unlock()
		wg.Add(1)
		go func(req rpcMessage) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				mu.Lock()
				delete(inflight, key)
				mu.Unlock()
				cancel()
			}()
			reply := s.dispatchSafe(reqCtx, req)
			if reqCtx.Err() != nil && ctx.Err() == nil {
				// Cancelled by the client: it will not read a reply.
				return
			}
			// Best-effort: nothing we can do if the peer's gone.
			_ = t.Send(ctx, reply)
		}(msg)
	}
}

// maxConcurrentDispatch bounds how many requests a single Server.Serve
// loop will handle concurrently, capping goroutine growth under a flood.
const maxConcurrentDispatch = 64

// startError returns a transport's listener bind error when it exposes
// one, so Serve can report a failed bind instead of a silent nil.
func startError(t Transport) error {
	if se, ok := t.(interface{ StartError() error }); ok {
		return se.StartError()
	}
	return nil
}

// dispatchSafe runs dispatch with panic recovery so a misbehaving
// tool (nil deref, etc.) becomes a JSON-RPC error reply instead of
// crashing the whole server process. This matters most on the stdio
// path where a single panic would otherwise take down the child.
func (s *Server) dispatchSafe(ctx context.Context, req rpcMessage) (reply rpcMessage) {
	defer func() {
		if r := recover(); r != nil {
			reply = errorReply(req.ID, ErrCodeInternalError, fmt.Sprintf("tool panicked: %v", r), "")
		}
	}()
	return s.dispatch(ctx, req)
}

// requestVersion returns the protocol version a request declares in its
// _meta, or "" when it declares none (a handshake-based client).
func requestVersion(params json.RawMessage) string {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return ""
	}
	var v string
	if raw, ok := p.Meta[metaProtocolVersion]; ok {
		_ = json.Unmarshal(raw, &v)
	}
	return v
}

// checkModernMeta validates the _meta of a request that declares a
// protocol version. It returns an error reply, or nil when the request
// may proceed.
func checkModernMeta(req rpcMessage, version string) *rpcMessage {
	if !isModernVersion(version) && !isLegacyVersion(version) {
		data, _ := json.Marshal(unsupportedVersionData{Supported: SupportedProtocolVersions(), Requested: version})
		reply := rpcMessage{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{
			Code: ErrCodeUnsupportedVersion, Message: "Unsupported protocol version", Data: data,
		}}
		return &reply
	}
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(req.Params, &p)
	raw, ok := p.Meta[metaClientCapabilities]
	var caps map[string]json.RawMessage
	if !ok || json.Unmarshal(raw, &caps) != nil || caps == nil {
		reply := errorReply(req.ID, ErrCodeInvalidParams, "invalid params", "_meta."+metaClientCapabilities+" must be an object")
		return &reply
	}
	return nil
}

// dispatch handles one inbound request and returns the response
// frame (success or error) to send back.
func (s *Server) dispatch(ctx context.Context, req rpcMessage) rpcMessage {
	// JSON-RPC 2.0 requires every request to carry `"jsonrpc": "2.0"`.
	if req.JSONRPC != "2.0" {
		return errorReply(req.ID, ErrCodeInvalidRequest, "invalid request", `"jsonrpc" must be "2.0"`)
	}
	version := requestVersion(req.Params)
	if version != "" {
		if reply := checkModernMeta(req, version); reply != nil {
			return *reply
		}
	}
	// A request that declares a stateless revision gets that revision's
	// result shape; a request that declares a handshake-based revision in
	// _meta, or none, gets the legacy shape.
	modern := isModernVersion(version)

	switch req.Method {
	case MethodDiscover:
		if version == "" {
			return errorReply(req.ID, ErrCodeInvalidParams, "invalid params", "_meta."+metaProtocolVersion+" is required")
		}
		return s.handleDiscover(req)
	case MethodToolsList:
		return s.handleToolsList(req, modern)
	case MethodToolsCall:
		return s.handleToolsCall(ctx, req, modern)
	case MethodInitialize:
		if modern {
			break
		}
		return s.handleInitialize(req)
	case MethodPing:
		if modern {
			break
		}
		return successReply(req.ID, struct{}{})
	}
	return errorReply(req.ID, ErrCodeMethodNotFound, "method not found", req.Method)
}

// complete returns the fields of a complete stateless-revision result.
func (s *Server) complete() resultFields {
	return resultFields{ResultType: resultComplete, Meta: map[string]any{metaServerInfo: s.info}}
}

func (s *Server) handleDiscover(req rpcMessage) rpcMessage {
	ttl := int64(0)
	return successReply(req.ID, discoverResult{
		resultFields:      s.complete(),
		SupportedVersions: SupportedProtocolVersions(),
		Capabilities:      Capabilities{Tools: &ToolsCapability{}},
		Instructions:      s.Instructions,
		TTLMs:             &ttl,
		CacheScope:        "public",
	})
}

func (s *Server) handleInitialize(req rpcMessage) rpcMessage {
	// Echo the client's requested protocol version only when it is a
	// handshake-based revision we serve; otherwise answer with the newest
	// one, which the client may accept or reject.
	var params initializeParams
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &params)
	}
	version := LegacyProtocolVersion
	if isLegacyVersion(params.ProtocolVersion) {
		version = params.ProtocolVersion
	}
	return successReply(req.ID, initializeResult{
		ProtocolVersion: version,
		Capabilities:    Capabilities{Tools: &ToolsCapability{}},
		ServerInfo:      s.info,
		Instructions:    s.Instructions,
	})
}

// toolDefs returns the MCP descriptions of the registry's tools.
func (s *Server) toolDefs() ([]ToolDef, error) {
	if s.reg == nil {
		return []ToolDef{}, nil
	}
	tools := s.reg.Tools()
	out := make([]ToolDef, 0, len(tools))
	for _, tl := range tools {
		raw, err := json.Marshal(tl.Schema())
		if err != nil {
			return nil, err
		}
		def := ToolDef{Name: tl.Name(), Description: tl.Description(), InputSchema: raw}
		if s.DescribeTool != nil {
			s.DescribeTool(tl, &def)
		}
		out = append(out, def)
	}
	return out, nil
}

func (s *Server) handleToolsList(req rpcMessage, modern bool) rpcMessage {
	var params toolsListParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errorReply(req.ID, ErrCodeInvalidParams, "invalid params", err.Error())
		}
	}
	if params.Cursor != "" {
		// The whole list goes out in one page, so no cursor is ever valid.
		return errorReply(req.ID, ErrCodeInvalidParams, "invalid params", "unknown cursor")
	}
	defs, err := s.toolDefs()
	if err != nil {
		return errorReply(req.ID, ErrCodeInternalError, "encode schema", err.Error())
	}
	out := toolsListResult{Tools: defs}
	if modern {
		ttl := s.ToolsTTL.Milliseconds()
		out.resultFields = s.complete()
		out.TTLMs = &ttl
		out.CacheScope = "public"
	}
	return successReply(req.ID, out)
}

func (s *Server) handleToolsCall(ctx context.Context, req rpcMessage, modern bool) rpcMessage {
	var params toolsCallParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errorReply(req.ID, ErrCodeInvalidParams, "invalid params", err.Error())
		}
	}
	if s.reg == nil {
		return errorReply(req.ID, ErrCodeInternalError, "no tool registry", "")
	}
	t, ok := s.reg.Get(params.Name)
	if !ok {
		return errorReply(req.ID, ErrCodeInvalidParams, "Unknown tool: "+params.Name, "")
	}
	var structured bool
	if s.DescribeTool != nil {
		def := ToolDef{Name: t.Name()}
		s.DescribeTool(t, &def)
		structured = len(def.OutputSchema) > 0
	}
	res := toolsCallResult{}
	if modern {
		res.ResultType = resultComplete
		res.Meta = map[string]any{metaServerInfo: s.info}
	}
	out, err := t.ExecuteJSON(ctx, params.Arguments)
	if err != nil {
		// Tool failures, invalid arguments included, are results with
		// isError set, so the model sees them and can correct itself.
		res.Content = []ContentPart{{Type: "text", Text: err.Error()}}
		res.IsError = true
		return successReply(req.ID, res)
	}
	res.Content = []ContentPart{{Type: "text", Text: string(out)}}
	if structured && json.Valid(out) {
		res.StructuredContent = out
	}
	return successReply(req.ID, res)
}

func successReply(id json.RawMessage, result any) rpcMessage {
	raw, err := json.Marshal(result)
	if err != nil {
		return errorReply(id, ErrCodeInternalError, "encode result", err.Error())
	}
	return rpcMessage{JSONRPC: "2.0", ID: id, Result: raw}
}

func errorReply(id json.RawMessage, code int, message, detail string) rpcMessage {
	e := &RPCError{Code: code, Message: message}
	if detail != "" {
		e.Data, _ = json.Marshal(map[string]string{"detail": detail})
	}
	if id == nil {
		id = json.RawMessage("null")
	}
	return rpcMessage{JSONRPC: "2.0", ID: id, Error: e}
}
