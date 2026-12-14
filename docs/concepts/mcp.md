# mcp

`pkg/mcp` is galdor's implementation of the Model Context Protocol — the protocol for connecting LLM applications to external tools and data sources over JSON-RPC 2.0. Two sides are supported in one package: a **Client** that consumes a remote MCP server's tools (and exposes them as a galdor `tool.Registry`), and a **Server** that wraps any galdor `tool.Registry` and serves it to MCP clients like Claude Desktop. Three transports ship: **stdio** (child process), **Streamable HTTP**, and the deprecated **HTTP+SSE**.

The package speaks MCP **2026-07-28**, the stateless revision, by default, and stays compatible with the handshake-based revisions **2024-11-05** through **2025-11-25** on both sides.

What's in scope: `server/discover`, `tools/list`, `tools/call`, cancellation, and the `initialize` handshake for older peers. Not implemented: resources, prompts, completions, `subscriptions/listen`, and the client input a server may request mid-call (elicitation, sampling, roots).

## Protocol revisions

In 2026-07-28 there is no handshake. Every request carries the protocol version, the client's identity and its capabilities in `_meta`:

```json
{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {
  "name": "add", "arguments": {"a": 2, "b": 3},
  "_meta": {
    "io.modelcontextprotocol/protocolVersion": "2026-07-28",
    "io.modelcontextprotocol/clientInfo": {"name": "galdor", "version": "0"},
    "io.modelcontextprotocol/clientCapabilities": {}
  }}}
```

Every result carries `resultType: "complete"` and the server's identity in its `_meta`; list results add `ttlMs` and `cacheScope`.

The older revisions open a session with `initialize`, then send requests without `_meta`. Both sides of this package handle both eras:

- **Server.** A request that carries `_meta` is served on its own, with no prior handshake. A client that opens with `initialize` is served under the revision the two negotiate, as before. One server, one endpoint, both eras at once.
- **Client.** `Initialize` probes with `server/discover`. A server that answers it is modern, and the client keeps using 2026-07-28 (or the newest version both sides support). A server that answers with any other error, or not at all within five seconds, is taken to be older: the client falls back to `initialize` and uses the negotiated revision for every later request.

```go
mcp.ProtocolVersion             // "2026-07-28"
mcp.LegacyProtocolVersion       // "2025-11-25", what the client asks for in initialize
mcp.SupportedProtocolVersions() // every revision, newest first
```

## Core types

```go
type Transport interface {
    Send(ctx context.Context, msg any) error
    Recv(ctx context.Context) ([]byte, error)
    Close() error
}

func NewStdioTransport(r io.Reader, w io.Writer) Transport
func NewStreamableHTTPTransport(addr string) Transport                                  // server
func NewStreamableHTTPClientTransport(url string, opts ...HTTPClientOption) (Transport, error) // client
func NewSSETransport(addr string) Transport                                             // deprecated
func NewSSEClientTransport(url string, opts ...SSEClientOption) (Transport, error)      // deprecated

type Client struct { /* unexported */ }
func NewClient(t Transport, opts ...ClientOption) *Client
func WithClientInfo(info ClientInfo) ClientOption
func WithCallTimeout(d time.Duration) ClientOption

type Implementation struct {
    Name, Title, Version, Description, WebsiteURL string
    Icons []Icon
}
type ServerInfo = Implementation
type ClientInfo = Implementation

type Server struct {
    Strict       bool                                  // reject handshake-based requests before initialize
    Instructions string                                // guidance returned by server/discover and initialize
    DescribeTool func(t tool.AnyTool, def *ToolDef)    // add titles, annotations, output schemas, icons
    ToolsTTL     time.Duration                         // how long clients may cache the tool list
}
func NewServer(reg *tool.Registry, info ServerInfo) *Server
```

`ServerInfo` defaults `Name` to `"galdor-mcp"` and `Version` to `"0"` when fields are empty.

## Consuming an MCP server (client)

Connect, initialize, list, call:

```go
import (
    "github.com/YasserCR/galdor/pkg/mcp"
    "github.com/YasserCR/galdor/pkg/agent"
)

cmd := exec.Command("./remote-mcp-server")
stdin, _  := cmd.StdinPipe()
stdout, _ := cmd.StdoutPipe()
_ = cmd.Start()

c := mcp.NewClient(mcp.NewStdioTransport(stdout, stdin))
defer c.Close()

_ = c.Initialize(ctx)
defs, _ := c.ListTools(ctx)
out, err := c.CallTool(ctx, "weather", json.RawMessage(`{"city":"Quito"}`))
```

After `Initialize`, `c.ProtocolVersion()` is the revision in use, `c.ServerInfo()` and `c.ServerCapabilities()` describe the server, and `c.Instructions()` holds its guidance for the model. `Initialize` is optional against a server you know speaks 2026-07-28.

`ListTools` follows pagination cursors and returns each tool's full description:

```go
type ToolDef struct {
    Name, Title, Description string
    InputSchema  json.RawMessage
    OutputSchema json.RawMessage   // set when the tool returns structured content
    Annotations  *ToolAnnotations  // readOnlyHint, destructiveHint, idempotentHint, openWorldHint
    Icons        []Icon
    Meta         map[string]any
}
def.DisplayName() // Title, then Annotations.Title, then Name
```

Tool annotations are hints. Trust them only from a server you trust.

`CallTool` returns the text content of the reply, or its structured content when there is no text. When the server marks the result as `isError`, the text is returned as the error message so callers see what went wrong without parsing. `CallToolResult` returns everything:

```go
res, err := c.CallToolResult(ctx, "weather", args)
res.Content           // []ContentPart: text, image, audio, resource_link, resource
res.StructuredContent // json.RawMessage, when the tool returns one
res.IsError           // the tool ran and failed; Content describes why
res.Text()            // the text parts, joined
```

A tool that fails is not a Go error from `CallToolResult`: its result has `IsError` set. A server error (unknown tool, unsupported version) is a `*mcp.RPCError`, whose `Code` you can test with `errors.As`. A call that needs client input the client doesn't provide returns `mcp.ErrInputRequired`.

Cancelling the context of a call cancels it on the server too: over stdio the client sends `notifications/cancelled`, over Streamable HTTP it closes the request.

## Plug a remote server straight into an agent

`AsRegistry` adapts every advertised tool into a galdor `tool.AnyTool` and bundles them in a `*tool.Registry` — ready for `agent.Config.Tools`:

```go
c := mcp.NewClient(mcp.NewStdioTransport(stdout, stdin))
_ = c.Initialize(ctx)
reg, _ := c.AsRegistry(ctx)

answer, _ := agent.Run(ctx, agent.Config{
    Provider: p, Model: "claude-haiku-4-5", Tools: reg,
}, "What's the weather in Quito?")
```

Each adapter tool's `ExecuteJSON` proxies to the server; the agent's ReAct loop never knows the tools live in another process. It returns the tool's structured content when there is any. Otherwise it returns the reply text itself when that text is a JSON object or array, as galdor's server and most servers that answer in JSON send it, and wraps any other text in `{"text": "..."}`, so downstream consumers always see valid JSON.

## Exposing a galdor registry as an MCP server

```go
import (
    "github.com/YasserCR/galdor/pkg/mcp"
    "github.com/YasserCR/galdor/pkg/tool"
    "github.com/YasserCR/galdor/pkg/tool/builtins"
)

now, _  := builtins.NewTimeTool()
math, _ := builtins.NewMathTool()
reg, _  := tool.NewRegistry(now, math, yourCustomTool)

srv := mcp.NewServer(reg, mcp.ServerInfo{Name: "my-tools", Version: "0.1"})
srv.Instructions = "Clock and calculator. Use math for any arithmetic."

_ = srv.Serve(ctx, mcp.NewStdioTransport(os.Stdin, os.Stdout))
```

Point Claude Desktop's `claude_desktop_config.json` at the compiled binary and restart — the tools appear in the picker. The server runs each request in its own goroutine, so a slow tool doesn't block other calls.

A tool's failure, an invalid argument included, comes back as a result with `isError: true` and the error text, so the model sees it and can correct itself. A call to a tool the registry doesn't have is a protocol error (`-32602`).

### Describing tools

A `tool.AnyTool` carries a name, a description and an input schema. `DescribeTool` fills in the rest of the MCP description:

```go
readOnly := true
srv.DescribeTool = func(t tool.AnyTool, def *mcp.ToolDef) {
    switch t.Name() {
    case "time":
        def.Title = "Current time"
        def.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: &readOnly}
    case "math":
        def.OutputSchema = json.RawMessage(`{"type":"object","properties":{"result":{"type":"number"}}}`)
    }
}
```

A tool with an `OutputSchema` returns its JSON output as `structuredContent` as well as text.

## Strict mode

`Server.Strict = true` rejects requests from handshake-based clients that arrive before `initialize` completes, with a JSON-RPC `InvalidRequest` error. Requests that carry 2026-07-28 `_meta` are never affected: they need no handshake.

## Stdio framing

`NewStdioTransport` reads and writes one JSON object per line. Trailing `\r` is stripped (Windows pipes). Empty lines are skipped for the benefit of servers that emit them for human readability. Concurrent `Send` calls are safe — a mutex serializes writes so frames stay intact. `Recv` blocks on the underlying reader; ctx cancellation is best-effort because `os.Stdin` doesn't honor deadlines.

## Streamable HTTP transport

`NewStreamableHTTPTransport(addr)` binds an HTTP server with a single endpoint, `POST /`. Each request is its own POST, answered with its JSON-RPC response as `application/json`. Any number of clients can share the endpoint, and they may reuse each other's JSON-RPC ids.

```go
srv := mcp.NewServer(reg, mcp.ServerInfo{Name: "my-tools", Version: "0.1"})
_ = srv.Serve(ctx, mcp.NewStreamableHTTPTransport("127.0.0.1:8080"))
```

A 2026-07-28 request carries headers that mirror its body, so gateways can route without parsing JSON:

| Header | Value |
|---|---|
| `MCP-Protocol-Version` | the `_meta` protocol version |
| `Mcp-Method` | the JSON-RPC method |
| `Mcp-Name` | the tool name, on `tools/call` |
| `Mcp-Param-{Name}` | a tool argument whose schema property has `"x-mcp-header": "{Name}"` |

The server answers:

| Case | Status | JSON-RPC error |
|---|---|---|
| A header is missing or does not match the body | 400 | `-32020` (`mcp.ErrCodeHeaderMismatch`) |
| `_meta` lacks the client capabilities | 400 | `-32602` |
| The protocol version is not supported | 400 | `-32022` (`mcp.ErrCodeUnsupportedVersion`), with the supported versions in `data` |
| The method is not implemented | 404 | `-32601` |
| The `Origin` header is not a loopback origin | 403 | — |
| `GET` | 405 | — |

A client that disconnects before its response cancels the request on the server.

Clients of the older revisions are served as before: the server mints a session id on the response to `initialize`, later requests echo it in `Mcp-Session-Id` (a wrong one gets 404), and `DELETE` ends the session.

On the client side, `NewStreamableHTTPClientTransport(url)` POSTs each request and queues the reply for `Recv`, whether the server answers with JSON or an SSE stream. It sets the headers above from each request's body, including `Mcp-Param-*` for the tools it has listed, and leaves out of `tools/list` results any tool whose `x-mcp-header` annotations are invalid. Values that aren't plain ASCII travel Base64-encoded as `=?base64?…?=`. After a fallback to `initialize`, it echoes the server's session id and the negotiated `MCP-Protocol-Version` instead.

## HTTP+SSE transport (deprecated)

The specification deprecates the HTTP+SSE transport of the 2024-11-05 revision. Use it only for peers that speak nothing newer. It carries handshake-based clients only.

`NewSSETransport(addr)` binds an HTTP server to `addr` and mounts two routes:

- `GET /sse` — the client opens a Server-Sent Events stream. The first event is `event: endpoint`, with the URL the client must POST requests to (e.g. `/messages?sessionId=xxx`). Subsequent events are `event: message` carrying JSON-RPC reply frames.
- `POST /messages?sessionId=...` — the client POSTs JSON-RPC requests. The server returns `202 Accepted` and pushes the matching response down the SSE stream.

At most one SSE stream is active at a time: if a second client connects, the first session's stream is torn down (its stale `POST /messages?sessionId=...` returns 404).

`NewSSEClientTransport(url)` dials such a server. `Client.Initialize` falls back to the `initialize` handshake over it.

## Choosing a transport

- **stdio** — your binary is spawned as a subprocess by the IDE. Single client per process, no networking. The default for Claude Desktop, Cursor, Zed, Antigravity.
- **Streamable HTTP** — your server is a long-lived daemon. One endpoint serves any number of clients of either era.
- **HTTP+SSE** — only for a peer that speaks nothing newer.

The same `*Server` can `Serve` any transport; run two `Serve` loops to offer two.

## From the CLI (`galdor mcp`)

The CLI wraps the same `Server` and `Client` for two jobs: serving galdor's builtin tools, and debugging any MCP server.

**Serve builtins.** stdio by default (the transport Claude Desktop and most hosts launch), or Streamable HTTP with `--http`:

```bash
galdor mcp serve                                   # stdio: time + math
galdor mcp serve --base-dir ./docs                 # adds file_read, confined to ./docs
galdor mcp serve --allow-host api.example.com      # adds http_get, host-restricted
galdor mcp serve --http 127.0.0.1:4000             # Streamable HTTP listener
```

`time` and `math` need no configuration and are always served. `file_read` appears only with `--base-dir` (so an LLM is never handed an unconfined filesystem read); `http_get` only with `--allow-host` (repeatable) or `--allow-any-host`. Narrow further with `--tools time,math`.

**Inspect a server.** `ls` lists tools, `call` invokes one. The target is either an `http(s)://` URL (Streamable HTTP) or a subprocess after `--` (stdio):

```bash
galdor mcp ls   http://127.0.0.1:4000
galdor mcp ls   -- npx -y @modelcontextprotocol/server-everything
galdor mcp call http://127.0.0.1:4000 math '{"op":"add","a":2,"b":3}'
galdor mcp call echo '{"text":"hi"}' -- some-mcp-server      # tool+args before --, command after
```

The CLI client speaks stdio and Streamable HTTP, and works with servers of either era. Under the hood `galdor mcp ls -- galdor mcp serve` is the same `Client`/`Server` pair this page documents, wired end to end.

## Gotchas

- Tool failures come back as a result with `isError: true` and the error text in `content`. JSON-RPC errors are for protocol failures: parse errors, unknown methods or tools, invalid params, unsupported versions.
- The client's dispatch loop ignores server-initiated notifications (progress, log messages).
- A call whose server answers `resultType: "input_required"` fails with `mcp.ErrInputRequired`: the client does not provide elicitation, sampling or roots.
- `Close()` is idempotent on both sides — call it from a deferred shutdown path without checking error semantics.
- The stdio transport's `Close()` calls `Close()` on `w` if it implements `io.Closer`. For paired stdin/stdout pipes that matters; for `os.Stdin` / `os.Stdout` it's a no-op.
- An empty `tool.Registry` is legal; `tools/list` just returns `[]`.
- Against a server that silently ignores the `server/discover` probe, `Initialize` waits up to five seconds before falling back to `initialize`.

## See also

- [tool](tool.md) — the `Registry` both sides traffic in.
- [agent](agent.md) — `AsRegistry` plugs straight into `agent.Config`.
- [a2a](a2a.md) — peer-to-peer agents (different problem; both ride JSON-RPC 2.0).
- [`examples/integration-mcp-server`](../../examples/integration-mcp-server/) — full Claude Desktop wiring.
