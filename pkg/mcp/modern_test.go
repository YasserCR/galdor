package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/mcp"
	"github.com/YasserCR/galdor/pkg/tool"
)

const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

// rawExchange sends one frame to a server over stdio and returns the reply.
func rawExchange(t *testing.T, srv *mcp.Server, frames ...string) []map[string]any {
	t.Helper()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	stop := runServer(t, srv, serverT)
	defer stop()
	defer func() { _ = clientT.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out []map[string]any
	for _, f := range frames {
		if err := clientT.Send(ctx, json.RawMessage(f)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(f, `"id"`) {
			continue // notification: no reply
		}
		b, err := clientT.Recv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func errCode(m map[string]any) int {
	e, ok := m["error"].(map[string]any)
	if !ok {
		return 0
	}
	return int(e["code"].(float64))
}

func TestModern_ClientStaysModern(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	srv := mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv", Version: "1.2"})
	srv.Instructions = "Arithmetic and echo."
	stop := runServer(t, srv, serverT)
	defer stop()
	c := mcp.NewClient(clientT)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.ProtocolVersion(); got != mcp.ProtocolVersion {
		t.Errorf("ProtocolVersion = %q, want %q", got, mcp.ProtocolVersion)
	}
	if got := c.ServerInfo(); got.Name != "srv" || got.Version != "1.2" {
		t.Errorf("ServerInfo = %+v", got)
	}
	if got := c.Instructions(); got != "Arithmetic and echo." {
		t.Errorf("Instructions = %q", got)
	}
	if c.ServerCapabilities().Tools == nil {
		t.Error("tools capability missing")
	}
	text, err := c.CallTool(ctx, "add", json.RawMessage(`{"a":2,"b":3}`))
	if err != nil || !strings.Contains(text, `"sum":5`) {
		t.Fatalf("CallTool = %q, %v", text, err)
	}
}

func TestModern_ResultShapes(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv", Version: "1"})
	srv.ToolsTTL = time.Minute
	got := rawExchange(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+modernMeta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{`+modernMeta+`}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
	)
	disc := got[0]["result"].(map[string]any)
	if disc["resultType"] != "complete" || disc["cacheScope"] != "public" || disc["ttlMs"] == nil {
		t.Errorf("discover result = %v", disc)
	}
	versions := disc["supportedVersions"].([]any)
	if versions[0] != mcp.ProtocolVersion || len(versions) != len(mcp.SupportedProtocolVersions()) {
		t.Errorf("supportedVersions = %v", versions)
	}
	if info := disc["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any); info["name"] != "srv" {
		t.Errorf("serverInfo = %v", info)
	}
	list := got[1]["result"].(map[string]any)
	if list["resultType"] != "complete" || list["ttlMs"].(float64) != 60000 || list["cacheScope"] != "public" {
		t.Errorf("modern tools/list result = %v", list)
	}
	legacy := got[2]["result"].(map[string]any)
	for _, k := range []string{"resultType", "ttlMs", "cacheScope", "_meta"} {
		if _, ok := legacy[k]; ok {
			t.Errorf("legacy tools/list result carries %q: %v", k, legacy)
		}
	}
}

func TestModern_Errors(t *testing.T) {
	t.Parallel()
	srv := mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv"})
	got := rawExchange(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope",`+modernMeta+`}}`,
		`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{`+modernMeta+`}}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping","params":{`+modernMeta+`}}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":7,"method":"server/discover"}`,
	)
	if errCode(got[0]) != mcp.ErrCodeUnsupportedVersion {
		t.Errorf("unknown version: %v", got[0])
	} else {
		data := got[0]["error"].(map[string]any)["data"].(map[string]any)
		if data["requested"] != "1900-01-01" || len(data["supported"].([]any)) == 0 {
			t.Errorf("unsupported version data = %v", data)
		}
	}
	for i, want := range []int{
		mcp.ErrCodeInvalidParams,  // missing client capabilities
		mcp.ErrCodeInvalidParams,  // unknown tool
		mcp.ErrCodeMethodNotFound, // initialize is not a stateless method
		mcp.ErrCodeMethodNotFound, // nor is ping
		0,                         // legacy ping
		mcp.ErrCodeInvalidParams,  // discover needs _meta
	} {
		if code := errCode(got[i+1]); code != want {
			t.Errorf("reply %d: code %d, want %d (%v)", i+2, code, want, got[i+1])
		}
	}
}

// legacyServer answers like a server of a handshake-based revision: it
// rejects anything before initialize, as many do.
func legacyServer(t *testing.T, tr mcp.Transport, seen *[]map[string]any, mu *sync.Mutex) {
	t.Helper()
	ctx := context.Background()
	for {
		b, err := tr.Recv(ctx)
		if err != nil {
			return
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		*seen = append(*seen, m)
		mu.Unlock()
		id, hasID := m["id"]
		if !hasID {
			continue
		}
		idb, _ := json.Marshal(id)
		var reply string
		switch m["method"] {
		case "initialize":
			reply = `{"jsonrpc":"2.0","id":` + string(idb) + `,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"old","version":"0.9"}}}`
		case "tools/list":
			reply = `{"jsonrpc":"2.0","id":` + string(idb) + `,"result":{"tools":[{"name":"t","inputSchema":{"type":"object"}}]}}`
		default:
			reply = `{"jsonrpc":"2.0","id":` + string(idb) + `,"error":{"code":-32601,"message":"Method not found"}}`
		}
		_ = tr.Send(ctx, json.RawMessage(reply))
	}
}

func TestModern_FallsBackToLegacy(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	var (
		mu   sync.Mutex
		seen []map[string]any
	)
	go legacyServer(t, serverT, &seen, &mu)
	c := mcp.NewClient(clientT)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.ProtocolVersion(); got != "2025-06-18" {
		t.Errorf("ProtocolVersion = %q, want the negotiated 2025-06-18", got)
	}
	if got := c.ServerInfo().Name; got != "old" {
		t.Errorf("ServerInfo.Name = %q", got)
	}
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 1 {
		t.Fatalf("ListTools = %v, %v", tools, err)
	}
	mu.Lock()
	defer mu.Unlock()
	methods := make([]string, 0, len(seen))
	for _, m := range seen {
		methods = append(methods, m["method"].(string))
	}
	want := []string{"server/discover", "initialize", "notifications/initialized", "tools/list"}
	if strings.Join(methods, ",") != strings.Join(want, ",") {
		t.Fatalf("methods sent = %v, want %v", methods, want)
	}
	if params, ok := seen[3]["params"].(map[string]any); ok {
		if _, has := params["_meta"]; has {
			t.Error("a request after a legacy handshake carries _meta")
		}
	}
}

func TestModern_DescribeToolAndStructuredContent(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	srv := mcp.NewServer(newTestRegistry(t), mcp.ServerInfo{Name: "srv"})
	readOnly := true
	srv.DescribeTool = func(tl tool.AnyTool, def *mcp.ToolDef) {
		if tl.Name() != "add" {
			return
		}
		def.Title = "Add numbers"
		def.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: &readOnly}
		def.OutputSchema = json.RawMessage(`{"type":"object","properties":{"sum":{"type":"integer"}}}`)
	}
	stop := runServer(t, srv, serverT)
	defer stop()
	c := mcp.NewClient(clientT)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defs, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var add mcp.ToolDef
	for _, d := range defs {
		if d.Name == "add" {
			add = d
		}
	}
	if add.DisplayName() != "Add numbers" || add.Annotations == nil || !*add.Annotations.ReadOnlyHint || len(add.OutputSchema) == 0 {
		t.Errorf("described tool = %+v", add)
	}
	res, err := c.CallToolResult(ctx, "add", json.RawMessage(`{"a":1,"b":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(res.StructuredContent) != `{"sum":3}` {
		t.Errorf("structured content = %s", res.StructuredContent)
	}
	reg, err := c.AsRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tl, _ := reg.Get("add")
	out, err := tl.ExecuteJSON(ctx, json.RawMessage(`{"a":4,"b":5}`))
	if err != nil || string(out) != `{"sum":9}` {
		t.Errorf("adapter returned %s, %v; want the structured content", out, err)
	}
	// A tool without an output schema still comes back wrapped as text.
	tl, _ = reg.Get("echo")
	out, err = tl.ExecuteJSON(ctx, json.RawMessage(`{"text":"hi"}`))
	if err != nil || !strings.HasPrefix(string(out), `{"text":`) {
		t.Errorf("echo adapter returned %s, %v", out, err)
	}
}

func TestModern_StdioCancellation(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	type in struct{}
	block, err := tool.NewTool("block", "Blocks until cancelled", func(ctx context.Context, _ in) (struct{}, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return struct{}{}, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := tool.NewRegistry(block)
	stop := runServer(t, mcp.NewServer(reg, mcp.ServerInfo{Name: "srv"}), serverT)
	defer stop()
	c := mcp.NewClient(clientT)
	defer c.Close()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { _, err := c.CallTool(ctx, "block", json.RawMessage(`{}`)); errCh <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("tool never started")
	}
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Errorf("CallTool error = %v, want context.Canceled", err)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("notifications/cancelled did not cancel the tool")
	}
}

func TestModern_InputRequired(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	go func() {
		ctx := context.Background()
		for {
			b, err := serverT.Recv(ctx)
			if err != nil {
				return
			}
			var m struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(b, &m)
			_ = serverT.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{"resultType":"input_required","requestState":"abc"}}`))
		}
	}()
	c := mcp.NewClient(clientT)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.CallTool(ctx, "x", nil); !errors.Is(err, mcp.ErrInputRequired) {
		t.Fatalf("err = %v, want ErrInputRequired", err)
	}
}

func TestModern_ListToolsFollowsCursors(t *testing.T) {
	t.Parallel()
	clientT, serverT, cleanup := pairedTransports()
	defer cleanup()
	go func() {
		ctx := context.Background()
		for {
			b, err := serverT.Recv(ctx)
			if err != nil {
				return
			}
			var m struct {
				ID     json.RawMessage `json:"id"`
				Params struct {
					Cursor string `json:"cursor"`
				} `json:"params"`
			}
			_ = json.Unmarshal(b, &m)
			page := `{"tools":[{"name":"a","inputSchema":{"type":"object"}}],"nextCursor":"p2"}`
			if m.Params.Cursor == "p2" {
				page = `{"tools":[{"name":"b","inputSchema":{"type":"object"}}]}`
			}
			_ = serverT.Send(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":`+page+`}`))
		}
	}()
	c := mcp.NewClient(clientT)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 2 || tools[1].Name != "b" {
		t.Fatalf("ListTools = %+v, %v", tools, err)
	}
}

// postModern POSTs body with the given headers to the endpoint.
func postModern(t *testing.T, url, body string, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, resp.Header
}

func TestModern_StreamableHTTPValidation(t *testing.T) {
	t.Parallel()
	baseURL, _, stop := startStreamableServer(t)
	defer stop()
	url := baseURL + "/"
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"},` + modernMeta + `}}`
	good := map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "echo"}

	status, m, h := postModern(t, url, call, good)
	if status != http.StatusOK || m["result"] == nil {
		t.Fatalf("valid call: %d %v", status, m)
	}
	if h.Get("Mcp-Session-Id") != "" {
		t.Error("a stateless request was given a session id")
	}
	if id, _ := m["id"].(float64); id != 1 {
		t.Errorf("reply id = %v, want the client's 1", m["id"])
	}

	cases := map[string]struct {
		headers map[string]string
		body    string
		status  int
		code    int
	}{
		"missing version header": {map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "echo"}, call, 400, mcp.ErrCodeHeaderMismatch},
		"version mismatch":       {map[string]string{"MCP-Protocol-Version": "2025-11-25", "Mcp-Method": "tools/call", "Mcp-Name": "echo"}, call, 400, mcp.ErrCodeHeaderMismatch},
		"method mismatch":        {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/list", "Mcp-Name": "echo"}, call, 400, mcp.ErrCodeHeaderMismatch},
		"name mismatch":          {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "add"}, call, 400, mcp.ErrCodeHeaderMismatch},
		"missing name":           {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call"}, call, 400, mcp.ErrCodeHeaderMismatch},
		"base64 name": {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "=?base64?ZWNobw==?="},
			call, 200, 0},
		"unsupported version": {map[string]string{"MCP-Protocol-Version": "1900-01-01", "Mcp-Method": "tools/list"},
			`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`,
			400, mcp.ErrCodeUnsupportedVersion},
		"unknown method": {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "resources/list"},
			`{"jsonrpc":"2.0","id":1,"method":"resources/list","params":{` + modernMeta + `}}`, 404, mcp.ErrCodeMethodNotFound},
		"missing capabilities": {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/list"},
			`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`,
			400, mcp.ErrCodeInvalidParams},
		"modern header, legacy body": {map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/list"},
			`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, 400, mcp.ErrCodeHeaderMismatch},
	}
	for name, c := range cases {
		status, m, _ := postModern(t, url, c.body, c.headers)
		if status != c.status || errCode(m) != c.code {
			t.Errorf("%s: %d code %d, want %d code %d (%v)", name, status, errCode(m), c.status, c.code, m)
		}
	}
}

func TestModern_StreamableHTTPClient(t *testing.T) {
	t.Parallel()
	baseURL, _, stop := startStreamableServer(t)
	defer stop()
	tr, err := mcp.NewStreamableHTTPClientTransport(baseURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(tr)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if c.ProtocolVersion() != mcp.ProtocolVersion {
		t.Errorf("ProtocolVersion = %q", c.ProtocolVersion())
	}
	text, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"over http"}`))
	if err != nil || !strings.Contains(text, "over http") {
		t.Fatalf("CallTool = %q, %v", text, err)
	}
}

func TestModern_StreamableHTTPDisconnectCancels(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	type in struct{}
	block, _ := tool.NewTool("block", "Blocks until cancelled", func(ctx context.Context, _ in) (struct{}, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return struct{}{}, ctx.Err()
	})
	reg, _ := tool.NewRegistry(block)
	baseURL, stop := startStreamableServerReg(t, reg)
	defer stop()

	ctx, cancel := context.WithCancel(context.Background())
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"block","arguments":{},` + modernMeta + `}}`
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/", strings.NewReader(body))
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "block")
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("tool never started")
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the request did not cancel the tool")
	}
}

func TestModern_HTTPClientParamHeaders(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		headers []http.Header
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch m.Method {
		case "tools/list":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"resultType":"complete","ttlMs":0,"cacheScope":"public","tools":[` +
				`{"name":"sql","inputSchema":{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"},"query":{"type":"string"}}}},` +
				`{"name":"bad","inputSchema":{"type":"object","properties":{"n":{"type":"number","x-mcp-header":"N"}}}}]}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"resultType":"complete","content":[{"type":"text","text":"ok"}]}}`))
		}
	}))
	defer ts.Close()
	tr, _ := mcp.NewStreamableHTTPClientTransport(ts.URL)
	c := mcp.NewClient(tr)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "sql" {
		t.Fatalf("tools = %+v; the tool with an invalid x-mcp-header should be left out", tools)
	}
	if _, err := c.CallTool(ctx, "sql", json.RawMessage(`{"region":"Zürich","query":"SELECT 1"}`)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	h := headers[len(headers)-1]
	if h.Get("Mcp-Method") != "tools/call" || h.Get("Mcp-Name") != "sql" || h.Get("MCP-Protocol-Version") != mcp.ProtocolVersion {
		t.Errorf("standard headers = %v", h)
	}
	if got := h.Get("Mcp-Param-Region"); got != "=?base64?WsO8cmljaA==?=" {
		t.Errorf("Mcp-Param-Region = %q", got)
	}
}

func TestModern_HTTPClientDeliversModernErrors(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		// An error without an id still answers the request just sent.
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2099-01-01"],"requested":"2026-07-28"}}}`))
	}))
	defer ts.Close()
	tr, _ := mcp.NewStreamableHTTPClientTransport(ts.URL)
	c := mcp.NewClient(tr)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.ListTools(ctx)
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.ErrCodeUnsupportedVersion {
		t.Fatalf("err = %v, want an RPCError with code %d", err, mcp.ErrCodeUnsupportedVersion)
	}
	if err = c.Initialize(ctx); err == nil || !strings.Contains(err.Error(), "2099-01-01") {
		t.Errorf("Initialize against a server sharing no version = %v", err)
	}
}

func TestModern_HTTPClientLegacyFallback(t *testing.T) {
	t.Parallel()
	var (
		mu   sync.Mutex
		seen []http.Header
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &m)
		switch {
		case m.Method == "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"old","version":"1"}}}`))
		case r.Header.Get("Mcp-Session-Id") != "sess-1":
			// A legacy server rejects sessionless requests with a plain body.
			http.Error(w, "Bad Request: No valid session ID provided", http.StatusBadRequest)
		case bytes.Contains(body, []byte(`"id"`)):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"tools":[]}}`))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer ts.Close()
	tr, _ := mcp.NewStreamableHTTPClientTransport(ts.URL)
	c := mcp.NewClient(tr)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if c.ProtocolVersion() != mcp.LegacyProtocolVersion {
		t.Errorf("ProtocolVersion = %q", c.ProtocolVersion())
	}
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	last := seen[len(seen)-1]
	if last.Get("MCP-Protocol-Version") != mcp.LegacyProtocolVersion || last.Get("Mcp-Session-Id") != "sess-1" {
		t.Errorf("legacy request headers = %v", last)
	}
}
