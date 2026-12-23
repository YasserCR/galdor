package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/mcp"
)

func TestServer_DefaultIdentity(t *testing.T) {
	t.Parallel()
	got := rawExchange(t, mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{}),
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01","capabilities":{}}}`,
	)
	res := got[0]["result"].(map[string]any)
	info := res["serverInfo"].(map[string]any)
	if info["name"] != "galdor-mcp" || info["version"] != "0" {
		t.Errorf("serverInfo = %v, want the defaults galdor-mcp / 0", info)
	}
	if res["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v, want the requested handshake revision echoed", res["protocolVersion"])
	}
	// A revision the server does not serve is answered with its newest
	// handshake-based one.
	if v := got[1]["result"].(map[string]any)["protocolVersion"]; v != mcp.LegacyProtocolVersion {
		t.Errorf("protocolVersion for an unknown request = %v, want %s", v, mcp.LegacyProtocolVersion)
	}
}

func TestServer_RequestErrors(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv"})
	cases := []struct {
		name   string
		frame  string
		code   int
		detail string
	}{
		{"tools/list params not an object", `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":"x"}`, mcp.ErrCodeInvalidParams, ""},
		{"tools/list with a cursor", `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"cursor":"abc"}}`, mcp.ErrCodeInvalidParams, "unknown cursor"},
		{"tools/call params not an object", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":[1]}`, mcp.ErrCodeInvalidParams, ""},
		{"unknown method", `{"jsonrpc":"2.0","id":5,"method":"resources/list"}`, mcp.ErrCodeMethodNotFound, "resources/list"},
	}
	frames := make([]string, 0, len(cases))
	for _, tc := range cases {
		frames = append(frames, tc.frame)
	}
	got := rawExchange(t, srv, frames...)
	for i, tc := range cases {
		if code := errCode(got[i]); code != tc.code {
			t.Errorf("%s: code %d, want %d (%v)", tc.name, code, tc.code, got[i])
			continue
		}
		if tc.detail != "" {
			data, _ := got[i]["error"].(map[string]any)["data"].(map[string]any)
			if data["detail"] != tc.detail {
				t.Errorf("%s: detail = %v, want %q", tc.name, data["detail"], tc.detail)
			}
		}
	}
}

func TestServer_ParseErrorReply(t *testing.T) {
	t.Parallel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serverT := mcp.NewStdioTransport(inR, outW)
	stop := runServer(t, mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv"}), serverT)
	defer stop()
	defer func() { _ = inW.Close(); _ = outR.Close() }()

	go func() { _, _ = inW.Write([]byte("{\"id\": nope}\n")) }()
	line, err := bufio.NewReader(outR).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.Unmarshal(line, &reply); err != nil {
		t.Fatalf("reply %q: %v", line, err)
	}
	if errCode(reply) != mcp.ErrCodeParseError {
		t.Errorf("reply = %v, want a parse error", reply)
	}
	// The frame's id cannot be recovered, so the reply's id is null.
	if id, ok := reply["id"]; !ok || id != nil {
		t.Errorf("parse error reply id = %v (present %v), want null", id, ok)
	}
}

func TestServer_NoRegistry(t *testing.T) {
	t.Parallel()
	got := rawExchange(t, mcp.NewServer(nil, mcp.ServerInfo{Name: "empty"}),
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"add","arguments":{}}}`,
	)
	tools, ok := got[0]["result"].(map[string]any)["tools"].([]any)
	if !ok || len(tools) != 0 {
		t.Errorf("tools/list without a registry = %v, want an empty array", got[0])
	}
	if code := errCode(got[1]); code != mcp.ErrCodeInternalError {
		t.Errorf("tools/call without a registry: code %d, want %d (%v)", code, mcp.ErrCodeInternalError, got[1])
	}
}

func TestServer_ToolFailureIsResult(t *testing.T) {
	t.Parallel()
	got := rawExchange(t, mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv"}),
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"a":"not a number"}}}`,
	)
	res, ok := got[0]["result"].(map[string]any)
	if !ok || res["isError"] != true {
		t.Fatalf("invalid arguments = %v, want a result with isError set", got[0])
	}
	content := res["content"].([]any)[0].(map[string]any)
	if content["type"] != "text" || content["text"] == "" {
		t.Errorf("error content = %v, want the failure as text", content)
	}
}

func TestServer_ServeWithCancelledContext(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv := mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv"})
	if err := srv.Serve(ctx, serverT); err != nil {
		t.Fatalf("Serve = %v, want nil on a cancelled context", err)
	}
	// Serve closes its transport on the way out.
	err := serverT.Send(context.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("Send after Serve returned = %v, want a closed-transport error", err)
	}
	_ = clientT.Close()
}
