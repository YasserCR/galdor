// Package mcp implements client and server sides of the Model Context
// Protocol (MCP), the protocol for connecting LLM applications to
// external tools and data sources.
//
// The package speaks the stateless 2026-07-28 revision by default:
// every request carries its protocol version, client identity and
// capabilities in _meta, and there is no handshake. It also serves and
// speaks the handshake-based revisions (2024-11-05 through 2025-11-25),
// so it works with clients and servers of either era.
//
// What is supported:
//
//   - server/discover — learn a server's versions, capabilities and
//     instructions
//   - tools/list — discover the tools a server exposes, with titles,
//     annotations, output schemas and icons
//   - tools/call — invoke a remote tool; results carry text, image,
//     audio and resource content, and structured content
//   - cancellation — notifications/cancelled on stdio, closing the
//     request on Streamable HTTP
//   - initialize, notifications/initialized and ping, for clients and
//     servers of the handshake-based revisions
//   - stdio transport — one JSON object per line over io.Reader /
//     io.Writer (NewStdioTransport), what desktop clients and IDE
//     plugins use when they spawn a child-process server
//   - Streamable HTTP transport — a single POST endpoint
//     (NewStreamableHTTPTransport, NewStreamableHTTPClientTransport),
//     with the MCP-Protocol-Version, Mcp-Method, Mcp-Name and
//     Mcp-Param-{Name} request headers
//   - HTTP+SSE transport of the 2024-11-05 revision (NewSSETransport,
//     NewSSEClientTransport), which the specification deprecates, for
//     peers that speak nothing newer
//
// All transports satisfy the same Transport interface so a Server
// or Client doesn't care which one it's running over:
//
//	srv := mcp.NewServer(reg, mcp.ServerInfo{Name: "galdor"})
//	_ = srv.Serve(ctx, mcp.NewStdioTransport(os.Stdin, os.Stdout))
//	// or
//	_ = srv.Serve(ctx, mcp.NewStreamableHTTPTransport("127.0.0.1:8080"))
//
// Client.AsRegistry converts a connected MCP server's tools into
// galdor tool.AnyTool values, ready to plug into pkg/agent's ReAct
// loop without glue code. Client.Initialize detects which era the
// server belongs to and falls back to the handshake when it must:
//
//	c := mcp.NewClient(mcp.NewStdioTransport(stdout, stdin))
//	_ = c.Initialize(ctx)
//	reg, _ := c.AsRegistry(ctx)
//	r, _ := agent.NewReAct(agent.Config{
//	    Provider: p, Model: "claude-haiku-4-5", Tools: reg,
//	})
//
// Server wraps any tool.Registry and exposes it over the MCP wire so
// a galdor process can be consumed by Claude Desktop, IDE plugins,
// or any other MCP-compatible client.
//
// Not implemented: resources, prompts, completions, subscriptions
// (subscriptions/listen), and the client input a server may request
// mid-call (elicitation, sampling, roots); a call that needs such input
// fails with ErrInputRequired.
package mcp
