package mcp

import (
	"encoding/json"
	"fmt"
	"slices"
)

// ProtocolVersion is the MCP revision this package speaks by default: the
// stateless revision, in which every request carries its protocol version,
// client identity and capabilities in _meta and there is no initialize
// handshake.
const ProtocolVersion = "2026-07-28"

// LegacyProtocolVersion is the newest revision that uses the initialize
// handshake. A Client falls back to it against servers that do not
// understand per-request metadata.
const LegacyProtocolVersion = "2025-11-25"

// modernVersions are the stateless revisions, newest first.
var modernVersions = []string{ProtocolVersion}

// legacyVersions are the handshake-based revisions, newest first.
var legacyVersions = []string{LegacyProtocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

// SupportedProtocolVersions returns every MCP revision this package
// serves and speaks, newest first: the stateless revisions, then the
// handshake-based ones.
func SupportedProtocolVersions() []string {
	return append(slices.Clone(modernVersions), legacyVersions...)
}

func isModernVersion(v string) bool { return slices.Contains(modernVersions, v) }
func isLegacyVersion(v string) bool { return slices.Contains(legacyVersions, v) }

// JSON-RPC 2.0 method names.
const (
	MethodDiscover    = "server/discover"
	MethodToolsList   = "tools/list"
	MethodToolsCall   = "tools/call"
	MethodCancelled   = "notifications/cancelled"
	MethodInitialize  = "initialize"                // legacy revisions only
	MethodInitialized = "notifications/initialized" // legacy revisions only
	MethodPing        = "ping"                      // legacy revisions only
)

// JSON-RPC 2.0 standard error codes.
const (
	ErrCodeParseError     = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternalError  = -32603
)

// MCP protocol error codes.
const (
	// ErrCodeHeaderMismatch reports HTTP headers that are missing or do
	// not match the request body.
	ErrCodeHeaderMismatch = -32020
	// ErrCodeMissingClientCapability reports a request that needs a
	// client capability the request did not declare.
	ErrCodeMissingClientCapability = -32021
	// ErrCodeUnsupportedVersion reports a protocol version the server
	// does not serve. Its data lists the supported versions.
	ErrCodeUnsupportedVersion = -32022
)

// Reserved _meta keys.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// Result types.
const (
	resultComplete      = "complete"
	resultInputRequired = "input_required"
)

// rpcMessage is the union of JSON-RPC request, response and
// notification shapes — distinguishable by which fields are present.
// We decode every incoming frame into this type and route on the
// non-zero fields.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error returned by the peer. Client methods
// return it as the error when the server answers with one, so callers
// can inspect Code with errors.As.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("mcp: JSON-RPC %d: %s", e.Code, e.Message)
}

// unsupportedVersionData is the data of an ErrCodeUnsupportedVersion error.
type unsupportedVersionData struct {
	Supported []string `json:"supported"`
	Requested string   `json:"requested"`
}

// Implementation identifies a client or server.
type Implementation struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	WebsiteURL  string `json:"websiteUrl,omitempty"`
	Icons       []Icon `json:"icons,omitempty"`
}

// ClientInfo identifies the calling application. It is sent with every
// request (and in the initialize request to legacy servers).
type ClientInfo = Implementation

// ServerInfo identifies the server. It is returned in the _meta of every
// result (and in the initialize result to legacy clients).
type ServerInfo = Implementation

// Icon is an image a client can display for a tool or implementation.
type Icon struct {
	Src      string   `json:"src"`
	MimeType string   `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
	Theme    string   `json:"theme,omitempty"` // "light" or "dark"
}

// Capabilities advertises which optional protocol features a side
// supports. A server returns its capabilities from server/discover; a
// client sends its own with every request.
type Capabilities struct {
	// Tools is non-nil when the server offers tools.
	Tools *ToolsCapability `json:"tools,omitempty"`
	// Extensions maps extension identifiers to their settings.
	Extensions map[string]json.RawMessage `json:"extensions,omitempty"`
	// Experimental holds non-standard capabilities.
	Experimental map[string]json.RawMessage `json:"experimental,omitempty"`
}

// ToolsCapability is the inner shape of Capabilities.Tools.
type ToolsCapability struct {
	ListChanged bool `json:"listChanged,omitempty"`
}

// initializeParams is the params payload for the legacy `initialize` method.
type initializeParams struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    Capabilities `json:"capabilities"`
	ClientInfo      ClientInfo   `json:"clientInfo"`
}

// initializeResult is the response payload for the legacy `initialize` method.
type initializeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    Capabilities `json:"capabilities"`
	ServerInfo      ServerInfo   `json:"serverInfo"`
	Instructions    string       `json:"instructions,omitempty"`
}

// requestParams carries the fields every request may have. Meta is the
// request's _meta; the stateless revisions require it.
type requestParams struct {
	Meta map[string]any `json:"_meta,omitempty"`
}

// resultFields are the fields every stateless-revision result carries.
// Both are omitted for legacy clients.
type resultFields struct {
	ResultType string         `json:"resultType,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// discoverResult is the response payload for `server/discover`.
type discoverResult struct {
	resultFields
	SupportedVersions []string     `json:"supportedVersions"`
	Capabilities      Capabilities `json:"capabilities"`
	Instructions      string       `json:"instructions,omitempty"`
	TTLMs             *int64       `json:"ttlMs,omitempty"`
	CacheScope        string       `json:"cacheScope,omitempty"`
}

// ToolAnnotations are hints about a tool's behavior. They are not
// guarantees: a client should trust them only from a trusted server.
// A nil pointer means the hint is absent; the specification's defaults
// are readOnly false, destructive true, idempotent false, openWorld true.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// ToolDef is the MCP description of a tool.
type ToolDef struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// InputSchema is a JSON Schema object (2020-12 unless it names
	// another dialect in $schema).
	InputSchema json.RawMessage `json:"inputSchema"`
	// OutputSchema, when set, describes the structured content the tool
	// returns. A server that sets it returns structured content that
	// conforms to it.
	OutputSchema json.RawMessage  `json:"outputSchema,omitempty"`
	Annotations  *ToolAnnotations `json:"annotations,omitempty"`
	Icons        []Icon           `json:"icons,omitempty"`
	Meta         map[string]any   `json:"_meta,omitempty"`
}

// DisplayName returns the name to show a person: Title, then
// Annotations.Title, then Name.
func (d ToolDef) DisplayName() string {
	if d.Title != "" {
		return d.Title
	}
	if d.Annotations != nil && d.Annotations.Title != "" {
		return d.Annotations.Title
	}
	return d.Name
}

// toolsListParams is the params payload for `tools/list`.
type toolsListParams struct {
	requestParams
	Cursor string `json:"cursor,omitempty"`
}

// toolsListResult is the response payload for `tools/list`.
type toolsListResult struct {
	resultFields
	Tools      []ToolDef `json:"tools"`
	NextCursor string    `json:"nextCursor,omitempty"`
	TTLMs      *int64    `json:"ttlMs,omitempty"`
	CacheScope string    `json:"cacheScope,omitempty"`
}

// toolsCallParams is the params payload for `tools/call`.
type toolsCallParams struct {
	requestParams
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult is the result of a tool call.
type ToolResult struct {
	// Content is the unstructured result, as a list of typed parts.
	Content []ContentPart `json:"content"`
	// StructuredContent is the structured result, when the tool returns
	// one. It conforms to the tool's OutputSchema if the tool has one.
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	// IsError reports that the tool ran and failed. The content then
	// describes the failure, for the model to read.
	IsError bool           `json:"isError,omitempty"`
	Meta    map[string]any `json:"_meta,omitempty"`
}

// Text returns the text parts of the result joined with newlines.
func (r *ToolResult) Text() string { return concatText(r.Content) }

// toolsCallResult is the wire shape of a tools/call result.
type toolsCallResult struct {
	ResultType        string          `json:"resultType,omitempty"`
	Meta              map[string]any  `json:"_meta,omitempty"`
	Content           []ContentPart   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// ContentPart is one element of a tool result's content list. Type
// selects which fields apply:
//
//   - "text": Text
//   - "image", "audio": Data (base64) and MimeType
//   - "resource_link": URI, Name, and optionally Title, Description,
//     MimeType and Size
//   - "resource": Resource, an embedded resource
type ContentPart struct {
	Type        string            `json:"type"`
	Text        string            `json:"text,omitempty"`
	Data        string            `json:"data,omitempty"`
	MimeType    string            `json:"mimeType,omitempty"`
	URI         string            `json:"uri,omitempty"`
	Name        string            `json:"name,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Size        *int64            `json:"size,omitempty"`
	Resource    *ResourceContents `json:"resource,omitempty"`
	Annotations *Annotations      `json:"annotations,omitempty"`
	Meta        map[string]any    `json:"_meta,omitempty"`
}

// MarshalJSON keeps the text of a text part even when it is empty: the
// field is required for that type.
func (p ContentPart) MarshalJSON() ([]byte, error) {
	type plain ContentPart
	if p.Type != "text" || p.Text != "" {
		return json.Marshal(plain(p))
	}
	return json.Marshal(struct {
		plain
		Text string `json:"text"`
	}{plain: plain(p)})
}

// ResourceContents is the content of an embedded resource: Text for a
// text resource, Blob (base64) for a binary one.
type ResourceContents struct {
	URI      string         `json:"uri"`
	MimeType string         `json:"mimeType,omitempty"`
	Text     string         `json:"text,omitempty"`
	Blob     string         `json:"blob,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// Annotations tell a client how to use or display a content part.
type Annotations struct {
	Audience     []string `json:"audience,omitempty"` // "user", "assistant"
	Priority     *float64 `json:"priority,omitempty"` // 0 to 1
	LastModified string   `json:"lastModified,omitempty"`
}

// cancelledParams is the params payload for `notifications/cancelled`.
type cancelledParams struct {
	RequestID json.RawMessage `json:"requestId"`
	Reason    string          `json:"reason,omitempty"`
}
