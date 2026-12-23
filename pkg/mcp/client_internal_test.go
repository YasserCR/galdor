package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer answers the requests a Client sends over a scriptTransport.
// reply is called for every frame the client sends, in order, on a single
// goroutine; it returns the members that follow "id" in the reply (for
// example `"result":{...}`), or "" to send nothing back.
type fakeServer struct {
	tr *scriptTransport

	mu   sync.Mutex
	sent []rpcMessage
}

func startFakeServer(t *testing.T, reply func(m rpcMessage) string) (*Client, *fakeServer, func()) {
	t.Helper()
	return startFakeServerOpts(t, reply)
}

func startFakeServerOpts(t *testing.T, reply func(m rpcMessage) string, opts ...ClientOption) (*Client, *fakeServer, func()) {
	t.Helper()
	fs := &fakeServer{tr: newScriptTransport()}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case m := <-fs.tr.sends:
				fs.mu.Lock()
				fs.sent = append(fs.sent, m)
				fs.mu.Unlock()
				body := reply(m)
				if body == "" || len(m.ID) == 0 {
					continue
				}
				select {
				case fs.tr.recv <- []byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,` + body + `}`):
				case <-fs.tr.done:
					return
				}
			case <-fs.tr.done:
				return
			}
		}
	}()
	c := NewClient(fs.tr, opts...)
	return c, fs, func() {
		_ = c.Close()
		<-stopped
	}
}

// methods returns the methods of the frames the client sent so far.
func (fs *fakeServer) methods() []string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	out := make([]string, 0, len(fs.sent))
	for _, m := range fs.sent {
		out = append(out, m.Method)
	}
	return out
}

// frames returns the frames the client sent so far.
func (fs *fakeServer) frames() []rpcMessage {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]rpcMessage(nil), fs.sent...)
}

const (
	discoverOK = `"result":{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},` +
		`"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"srv","version":"2"}}}`
	legacyInitOK = `"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"old","version":"1"},"instructions":"legacy"}`
)

// byMethod answers each method with the replies listed for it, in order;
// the last reply repeats once the list is exhausted.
func byMethod(replies map[string][]string) func(m rpcMessage) string {
	used := map[string]int{}
	return func(m rpcMessage) string {
		list := replies[m.Method]
		if len(list) == 0 {
			return ""
		}
		i := min(used[m.Method], len(list)-1)
		used[m.Method]++
		return list[i]
	}
}

func TestInitialize_Negotiation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		replies     map[string][]string
		wantErr     string // substring; "" means success
		wantCode    int    // RPCError code the error must carry, when non-zero
		wantVersion string
		wantMethods []string
		wantInitVer string // protocolVersion sent in initialize, when one is sent
	}{
		{
			name:        "stateless server",
			replies:     map[string][]string{MethodDiscover: {discoverOK}},
			wantVersion: ProtocolVersion,
			wantMethods: []string{MethodDiscover},
		},
		{
			name: "stateless server sharing only a handshake-based revision",
			replies: map[string][]string{
				MethodDiscover:   {`"result":{"resultType":"complete","supportedVersions":["2099-01-01","2025-06-18"]}`},
				MethodInitialize: {legacyInitOK},
			},
			wantVersion: "2025-06-18",
			wantMethods: []string{MethodDiscover, MethodInitialize, MethodInitialized},
			wantInitVer: "2025-06-18",
		},
		// A discover result the client cannot use is "anything else": the
		// server is taken to be handshake-based.
		{
			name: "discover result sharing no revision",
			replies: map[string][]string{
				MethodDiscover:   {`"result":{"supportedVersions":["2099-01-01"]}`},
				MethodInitialize: {legacyInitOK},
			},
			wantVersion: "2025-06-18",
			wantMethods: []string{MethodDiscover, MethodInitialize, MethodInitialized},
			wantInitVer: LegacyProtocolVersion,
		},
		{
			name: "discover result without versions",
			replies: map[string][]string{
				MethodDiscover:   {`"result":{"resultType":"complete","supportedVersions":[]}`},
				MethodInitialize: {legacyInitOK},
			},
			wantVersion: "2025-06-18",
			wantMethods: []string{MethodDiscover, MethodInitialize, MethodInitialized},
			wantInitVer: LegacyProtocolVersion,
		},
		{
			name: "discover result of an unknown type",
			replies: map[string][]string{
				MethodDiscover:   {`"result":{"resultType":"partial","supportedVersions":["2026-07-28"]}`},
				MethodInitialize: {legacyInitOK},
			},
			wantVersion: "2025-06-18",
			wantMethods: []string{MethodDiscover, MethodInitialize, MethodInitialized},
			wantInitVer: LegacyProtocolVersion,
		},
		{
			name: "unsupported version naming a handshake-based revision",
			replies: map[string][]string{
				MethodDiscover:   {`"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2025-06-18"],"requested":"2026-07-28"}}`},
				MethodInitialize: {legacyInitOK},
			},
			wantVersion: "2025-06-18",
			wantMethods: []string{MethodDiscover, MethodInitialize, MethodInitialized},
			wantInitVer: "2025-06-18",
		},
		{
			name: "unsupported version naming the stateless revision",
			replies: map[string][]string{
				MethodDiscover: {
					`"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2026-07-28"]}}`,
					discoverOK,
				},
			},
			wantVersion: ProtocolVersion,
			wantMethods: []string{MethodDiscover, MethodDiscover},
		},
		{
			name:        "header mismatch is not retried",
			replies:     map[string][]string{MethodDiscover: {`"error":{"code":-32020,"message":"Header mismatch"}`}},
			wantErr:     "Header mismatch",
			wantCode:    ErrCodeHeaderMismatch,
			wantVersion: ProtocolVersion,
			wantMethods: []string{MethodDiscover},
		},
		{
			name:        "missing client capability is not retried",
			replies:     map[string][]string{MethodDiscover: {`"error":{"code":-32021,"message":"Missing capability"}`}},
			wantErr:     "Missing capability",
			wantCode:    ErrCodeMissingClientCapability,
			wantVersion: ProtocolVersion,
			wantMethods: []string{MethodDiscover},
		},
		{
			name: "handshake-based server answering method not found",
			replies: map[string][]string{
				MethodDiscover:   {`"error":{"code":-32601,"message":"Method not found"}`},
				MethodInitialize: {`"result":{"protocolVersion":"2025-11-25","capabilities":{}}`},
			},
			wantVersion: LegacyProtocolVersion,
			wantMethods: []string{MethodDiscover, MethodInitialize, MethodInitialized},
			wantInitVer: LegacyProtocolVersion,
		},
		{
			name: "handshake negotiating a revision the client does not speak",
			replies: map[string][]string{
				MethodDiscover:   {`"error":{"code":-32601,"message":"Method not found"}`},
				MethodInitialize: {`"result":{"protocolVersion":"2023-01-01","capabilities":{}}`},
			},
			wantErr:     `negotiated protocol version "2023-01-01"`,
			wantVersion: ProtocolVersion,
			wantMethods: []string{MethodDiscover, MethodInitialize},
			wantInitVer: LegacyProtocolVersion,
		},
		{
			name: "handshake rejected",
			replies: map[string][]string{
				MethodDiscover:   {`"error":{"code":-32601,"message":"Method not found"}`},
				MethodInitialize: {`"error":{"code":-32603,"message":"boom"}`},
			},
			wantErr:     "boom",
			wantCode:    ErrCodeInternalError,
			wantVersion: ProtocolVersion,
			wantMethods: []string{MethodDiscover, MethodInitialize},
			wantInitVer: LegacyProtocolVersion,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, fs, stop := startFakeServer(t, byMethod(tc.replies))
			defer stop()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			err := c.Initialize(ctx)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("Initialize: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("Initialize error = %v, want it to contain %q", err, tc.wantErr)
			}
			if tc.wantCode != 0 {
				var rpcErr *RPCError
				if !errors.As(err, &rpcErr) || rpcErr.Code != tc.wantCode {
					t.Errorf("Initialize error = %v, want an RPCError with code %d", err, tc.wantCode)
				}
			}
			if got := c.ProtocolVersion(); got != tc.wantVersion {
				t.Errorf("ProtocolVersion = %q, want %q", got, tc.wantVersion)
			}
			// notifications/initialized follows the initialize reply
			// asynchronously from the fake's point of view; wait for it.
			deadline := time.Now().Add(2 * time.Second)
			for len(fs.methods()) < len(tc.wantMethods) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := strings.Join(fs.methods(), ","); got != strings.Join(tc.wantMethods, ",") {
				t.Errorf("methods sent = %s, want %s", got, strings.Join(tc.wantMethods, ","))
			}
			for _, f := range fs.frames() {
				if f.Method != MethodInitialize {
					continue
				}
				var p initializeParams
				if err := json.Unmarshal(f.Params, &p); err != nil {
					t.Fatal(err)
				}
				if p.ProtocolVersion != tc.wantInitVer {
					t.Errorf("initialize requested %q, want %q", p.ProtocolVersion, tc.wantInitVer)
				}
			}
		})
	}
}

func TestInitialize_LegacyHandshakeRecordsServerState(t *testing.T) {
	t.Parallel()
	c, _, stop := startFakeServer(t, byMethod(map[string][]string{
		MethodDiscover:   {`"error":{"code":-32601,"message":"Method not found"}`},
		MethodInitialize: {legacyInitOK},
	}))
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.ServerInfo(); got.Name != "old" || got.Version != "1" {
		t.Errorf("ServerInfo = %+v", got)
	}
	if c.Instructions() != "legacy" || c.ServerCapabilities().Tools == nil {
		t.Errorf("Instructions = %q, capabilities = %+v", c.Instructions(), c.ServerCapabilities())
	}
	if m := c.meta(); m != nil {
		t.Errorf("requests after a handshake carry _meta %v, want none", m)
	}
}

func TestInitialize_MalformedServerInfoIgnored(t *testing.T) {
	t.Parallel()
	c, _, stop := startFakeServer(t, byMethod(map[string][]string{
		MethodDiscover: {`"result":{"resultType":"complete","supportedVersions":["2026-07-28"],"instructions":"hi",` +
			`"_meta":{"io.modelcontextprotocol/serverInfo":"not an object"}}`},
	}))
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.ServerInfo(); got.Name != "" || got.Version != "" {
		t.Errorf("ServerInfo = %+v, want it left empty", got)
	}
	if c.Instructions() != "hi" {
		t.Errorf("Instructions = %q", c.Instructions())
	}
}

func TestInitialize_CancelledContextDoesNotFallBack(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, fs, stop := startFakeServer(t, func(m rpcMessage) string {
		if m.Method == MethodDiscover {
			cancel() // the server stalls and the caller gives up
		}
		return ""
	})
	defer stop()

	if err := c.Initialize(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Initialize = %v, want context.Canceled", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(fs.methods()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := strings.Join(fs.methods(), ","); got != MethodDiscover+","+MethodCancelled {
		t.Errorf("methods sent = %s, want the probe and its cancellation only", got)
	}
	var p cancelledParams
	if err := json.Unmarshal(fs.frames()[1].Params, &p); err != nil {
		t.Fatal(err)
	}
	if string(p.RequestID) != string(fs.frames()[0].ID) {
		t.Errorf("cancellation names request %s, want %s", p.RequestID, fs.frames()[0].ID)
	}
}

func TestInitialize_ConnectionLostDoesNotFallBack(t *testing.T) {
	t.Parallel()
	var tr *scriptTransport
	c, fs, stop := startFakeServer(t, func(m rpcMessage) string {
		if m.Method == MethodDiscover {
			_ = tr.Close() // the server goes away mid-probe
		}
		return ""
	})
	tr = fs.tr
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := c.Initialize(ctx)
	if !errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "connection closed") {
		t.Fatalf("Initialize = %v, want a connection-closed error wrapping io.EOF", err)
	}
	if got := strings.Join(fs.methods(), ","); got != MethodDiscover {
		t.Errorf("methods sent = %s, want only the probe", got)
	}
	// Later calls fail the same way instead of hanging.
	if _, err := c.ListTools(ctx); err == nil {
		t.Error("ListTools on a closed connection succeeded")
	}
}

func TestListTools_Errors(t *testing.T) {
	t.Parallel()
	endless := func() func(m rpcMessage) string {
		n := 0
		return func(rpcMessage) string {
			n++
			return `"result":{"tools":[],"nextCursor":"c` + strconv.Itoa(n) + `"}`
		}
	}
	cases := []struct {
		name      string
		reply     func(m rpcMessage) string
		wantErr   string
		wantIs    error
		wantPages int
	}{
		{
			name:      "input required",
			reply:     byMethod(map[string][]string{MethodToolsList: {`"result":{"resultType":"input_required"}`}}),
			wantIs:    ErrInputRequired,
			wantPages: 1,
		},
		{
			name: "cursor repeated",
			reply: byMethod(map[string][]string{MethodToolsList: {
				`"result":{"tools":[{"name":"a"}],"nextCursor":"same"}`,
			}}),
			wantErr:   `returned cursor "same" twice`,
			wantPages: 2,
		},
		{
			name:      "cursors never end",
			reply:     endless(),
			wantErr:   "did not finish within 100 pages",
			wantPages: maxListPages,
		},
		{
			name:      "undecodable result",
			reply:     byMethod(map[string][]string{MethodToolsList: {`"result":"tools"`}}),
			wantErr:   "decode tools/list result",
			wantPages: 1,
		},
		{
			name:      "unknown result type",
			reply:     byMethod(map[string][]string{MethodToolsList: {`"result":{"resultType":"later","tools":[]}`}}),
			wantErr:   "unknown result type",
			wantPages: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, fs, stop := startFakeServer(t, tc.reply)
			defer stop()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			tools, err := c.ListTools(ctx)
			if tools != nil {
				t.Errorf("tools = %+v, want nil on error", tools)
			}
			switch {
			case tc.wantIs != nil:
				if !errors.Is(err, tc.wantIs) {
					t.Errorf("err = %v, want %v", err, tc.wantIs)
				}
			case err == nil || !strings.Contains(err.Error(), tc.wantErr):
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErr)
			}
			if got := len(fs.methods()); got != tc.wantPages {
				t.Errorf("pages requested = %d, want %d", got, tc.wantPages)
			}
		})
	}
}

func TestListTools_ReplyWithoutResult(t *testing.T) {
	t.Parallel()
	// A reply carrying neither result nor error is an empty success.
	c, _, stop := startFakeServer(t, func(m rpcMessage) string {
		return `"comment":"neither result nor error"`
	})
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 0 {
		t.Fatalf("ListTools = %+v, %v; want no tools and no error", tools, err)
	}
}

func TestListTools_NotesServerInfo(t *testing.T) {
	t.Parallel()
	c, _, stop := startFakeServer(t, byMethod(map[string][]string{MethodToolsList: {
		`"result":{"tools":[],"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"lister","version":"7"}}}`,
	}}))
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.ServerInfo(); got.Name != "lister" || got.Version != "7" {
		t.Errorf("ServerInfo = %+v, want the identity from the result's _meta", got)
	}
}

func TestDispatch_SkipsUnroutableFrames(t *testing.T) {
	t.Parallel()
	var tr *scriptTransport
	c, fs, stop := startFakeServer(t, func(m rpcMessage) string {
		// Ahead of the reply: a malformed frame, a reply with no id, a
		// reply whose id is not one the client issues, and a reply to a
		// request that is not pending.
		tr.recv <- []byte(`not json`)
		tr.recv <- []byte(`{"jsonrpc":"2.0","result":{"tools":[{"name":"noid"}]}}`)
		tr.recv <- []byte(`{"jsonrpc":"2.0","id":"x","result":{"tools":[{"name":"strid"}]}}`)
		tr.recv <- []byte(`{"jsonrpc":"2.0","id":999,"result":{"tools":[{"name":"orphan"}]}}`)
		return `"result":{"tools":[{"name":"real"}]}`
	})
	tr = fs.tr
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "real" {
		t.Fatalf("tools = %+v, want only the real reply's", tools)
	}
}

func TestCallTool_ResultHandling(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		result   string
		wantText string
		wantErr  string
	}{
		{"text", `{"content":[{"type":"text","text":"a"},{"type":"image","data":"AA=="},{"type":"text","text":"b"}]}`, "a\nb", ""},
		{"structured content without text", `{"content":[],"structuredContent":{"n":1}}`, `{"n":1}`, ""},
		{"tool error with text", `{"content":[{"type":"text","text":"bad input"}],"isError":true}`, "bad input", `tool "t" returned error: bad input`},
		{"tool error without text", `{"content":[],"isError":true}`, "(server returned isError with no text content)", "isError with no text content"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _, stop := startFakeServer(t, func(rpcMessage) string { return `"result":` + tc.result })
			defer stop()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			text, err := c.CallTool(ctx, "t", json.RawMessage(`{}`))
			if text != tc.wantText {
				t.Errorf("text = %q, want %q", text, tc.wantText)
			}
			if tc.wantErr == "" && err != nil {
				t.Errorf("err = %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestCallTool_RPCErrorAndBadArguments(t *testing.T) {
	t.Parallel()
	c, fs, stop := startFakeServer(t, func(rpcMessage) string {
		return `"error":{"code":-32602,"message":"Unknown tool: t"}`
	})
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.CallTool(ctx, "t", json.RawMessage(`{}`))
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeInvalidParams || rpcErr.Message != "Unknown tool: t" {
		t.Fatalf("err = %v, want the server's RPCError", err)
	}
	if want := "mcp: JSON-RPC -32602: Unknown tool: t"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}

	// Arguments that are not JSON cannot be encoded and are never sent.
	if _, err = c.CallTool(ctx, "t", json.RawMessage(`{bad`)); err == nil || !strings.Contains(err.Error(), "encode params") {
		t.Fatalf("err = %v, want an encode error", err)
	}
	if n := len(fs.methods()); n != 1 {
		t.Errorf("frames sent = %d, want 1 (the malformed call must not go out)", n)
	}
}

func TestCallTool_DefaultTimeout(t *testing.T) {
	t.Parallel()
	c, fs, stop := startFakeServerOpts(t, func(rpcMessage) string { return "" }, WithCallTimeout(20*time.Millisecond))
	defer stop()

	// The caller's context has no deadline; the client's own one applies.
	_, err := c.CallTool(context.Background(), "t", json.RawMessage(`{}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(fs.methods()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := strings.Join(fs.methods(), ","); got != MethodToolsCall+","+MethodCancelled {
		t.Errorf("methods sent = %s, want the call and its cancellation", got)
	}
}

func TestAsRegistry_Adapter(t *testing.T) {
	t.Parallel()
	calls := map[string]string{
		"fail":    `"result":{"content":[{"type":"text","text":"nope"}],"isError":true}`,
		"silent":  `"result":{"content":[],"isError":true}`,
		"prose":   `"result":{"content":[{"type":"text","text":"hello"}]}`,
		"scalar":  `"result":{"content":[{"type":"text","text":" 42 "}]}`,
		"rpc":     `"error":{"code":-32603,"message":"down"}`,
		"jsonarr": `"result":{"content":[{"type":"text","text":" [1,2] "}]}`,
	}
	c, _, stop := startFakeServer(t, func(m rpcMessage) string {
		if m.Method == MethodToolsList {
			return `"result":{"tools":[` +
				`{"name":"fail","inputSchema":{"type":"object","properties":{"q":{"type":"string"}}}},` +
				`{"name":"silent"},{"name":"prose"},{"name":"scalar"},{"name":"rpc"},{"name":"jsonarr"}]}`
		}
		var p toolsCallParams
		_ = json.Unmarshal(m.Params, &p)
		return calls[p.Name]
	})
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reg, err := c.AsRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fail, _ := reg.Get("fail")
	if s := fail.Schema(); s == nil || s.Type != "object" || s.Properties["q"].Type != "string" {
		t.Errorf("Schema() = %+v, want the server's input schema", s)
	}
	cases := []struct {
		tool    string
		want    string
		wantErr string
	}{
		{"fail", "", `tool "fail" returned error: nope`},
		{"silent", "", "isError with no text content"},
		{"rpc", "", "down"},
		{"prose", `{"text":"hello"}`, ""},
		{"scalar", `{"text":" 42 "}`, ""},
		{"jsonarr", `[1,2]`, ""},
	}
	for _, tc := range cases {
		tl, ok := reg.Get(tc.tool)
		if !ok {
			t.Fatalf("%s missing from the registry", tc.tool)
		}
		out, err := tl.ExecuteJSON(ctx, json.RawMessage(`{}`))
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || out != nil {
				t.Errorf("%s: ExecuteJSON = %s, %v; want an error containing %q", tc.tool, out, err, tc.wantErr)
			}
			continue
		}
		if err != nil || string(out) != tc.want {
			t.Errorf("%s: ExecuteJSON = %s, %v; want %s", tc.tool, out, err, tc.want)
		}
	}
}

func TestAsRegistry_Errors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		reply   string
		wantErr string
	}{
		"list fails":        {`"error":{"code":-32603,"message":"list down"}`, "list down"},
		"schema not object": {`"result":{"tools":[{"name":"x","inputSchema":"string"}]}`, `parse schema for "x"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _, stop := startFakeServer(t, func(rpcMessage) string { return tc.reply })
			defer stop()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reg, err := c.AsRegistry(ctx)
			if reg != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("AsRegistry = %v, %v; want an error containing %q", reg, err, tc.wantErr)
			}
		})
	}
}

// stuckTransport's Recv ignores Close: it returns only when release is
// closed, then hands over one frame, then reports io.EOF.
type stuckTransport struct {
	sent    chan struct{}
	release chan struct{}
	once    sync.Once
	served  bool
}

func (s *stuckTransport) Send(_ context.Context, msg any) error {
	if m, ok := msg.(rpcMessage); ok && len(m.ID) > 0 {
		s.once.Do(func() { close(s.sent) })
	}
	return nil
}

func (s *stuckTransport) Recv(context.Context) ([]byte, error) {
	<-s.release
	if s.served {
		return nil, io.EOF
	}
	s.served = true
	return []byte(`{"jsonrpc":"2.0","id":12345,"result":{}}`), nil
}

func (s *stuckTransport) Close() error { return nil }

func TestClient_CloseWakesPendingCall(t *testing.T) {
	t.Parallel()
	tr := &stuckTransport{sent: make(chan struct{}), release: make(chan struct{})}
	c := NewClient(tr)
	errCh := make(chan error, 1)
	go func() {
		_, err := c.ListTools(context.Background())
		errCh <- err
	}()
	<-tr.sent
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errCh:
		if err == nil || err.Error() != "mcp: connection closed" {
			t.Errorf("err = %v, want mcp: connection closed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wake the pending call")
	}
	// Let the dispatch loop see one more frame: it must notice the
	// client is closed and stop (the package's leak check enforces it).
	close(tr.release)
}

func TestRPCError_NilAndDisplayName(t *testing.T) {
	t.Parallel()
	var nilErr *RPCError
	if nilErr.Error() != "" {
		t.Errorf("nil RPCError.Error() = %q, want empty", nilErr.Error())
	}
	cases := []struct {
		def  ToolDef
		want string
	}{
		{ToolDef{Name: "n", Title: "Title", Annotations: &ToolAnnotations{Title: "Ann"}}, "Title"},
		{ToolDef{Name: "n", Annotations: &ToolAnnotations{Title: "Ann"}}, "Ann"},
		{ToolDef{Name: "n", Annotations: &ToolAnnotations{}}, "n"},
		{ToolDef{Name: "n"}, "n"},
	}
	for _, tc := range cases {
		if got := tc.def.DisplayName(); got != tc.want {
			t.Errorf("DisplayName(%+v) = %q, want %q", tc.def, got, tc.want)
		}
	}
}
