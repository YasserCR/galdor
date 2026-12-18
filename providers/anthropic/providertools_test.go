package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// searchResponse is a web search reply in the documented shape: a
// search, its results with encrypted content, and cited text.
const searchResponse = `{
  "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-x",
  "content": [
    {"type": "text", "text": "I'll search."},
    {"type": "server_tool_use", "id": "srvtoolu_1", "name": "web_search", "input": {"query": "go release"}},
    {"type": "web_search_tool_result", "tool_use_id": "srvtoolu_1", "content": [
      {"type": "web_search_result", "url": "https://go.dev/doc/go1.27", "title": "Go 1.27", "encrypted_content": "ENC1", "page_age": "Aug 2026"}
    ]},
    {"type": "text", "text": "Go 1.27 is out.", "citations": [
      {"type": "web_search_result_location", "url": "https://go.dev/doc/go1.27", "title": "Go 1.27", "encrypted_index": "IDX1", "cited_text": "Go 1.27 is released"}
    ]}
  ],
  "stop_reason": "end_turn",
  "usage": {"input_tokens": 100, "output_tokens": 20, "server_tool_use": {"web_search_requests": 1}}
}`

// captureServer answers every request with body and records the request
// bodies it got.
func captureServer(t *testing.T, body string, got *[]map[string]json.RawMessage) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]json.RawMessage
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("request is not JSON: %v", err)
		}
		*got = append(*got, req)
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestProviderTools_DefaultDeclarations(t *testing.T) {
	t.Parallel()
	out, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
		Tools: []schema.ToolDef{{Name: "add", Schema: json.RawMessage(`{"type":"object"}`)}},
		ProviderTools: []schema.ProviderTool{
			{Kind: schema.ProviderToolWebSearch},
			{Kind: schema.ProviderToolWebFetch},
			{Kind: schema.ProviderToolCodeExecution},
		}}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(out.Tools)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"add","input_schema":{"type":"object"}},` +
		`{"type":"web_search_20250305","name":"web_search"},` +
		`{"type":"web_fetch_20250910","name":"web_fetch"},` +
		`{"type":"code_execution_20250825","name":"code_execution"}]`
	if string(b) != want {
		t.Errorf("tools = %s\nwant %s", b, want)
	}
}

func TestProviderTools_NativeDeclarationSentAsIs(t *testing.T) {
	t.Parallel()
	native := `{"type":"web_search_20260318","name":"web_search","max_uses":3,"allowed_domains":["go.dev"]}`
	out, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch, Native: json.RawMessage(native)}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Tools)
	if string(b) != "["+native+"]" {
		t.Errorf("tools = %s", b)
	}
}

func TestProviderTools_RejectsBadDeclarations(t *testing.T) {
	t.Parallel()
	for name, pt := range map[string]schema.ProviderTool{
		"no kind":       {},
		"unknown kind":  {Kind: "image_generation"},
		"native no obj": {Kind: schema.ProviderToolWebSearch, Native: json.RawMessage(`"web_search"`)},
	} {
		_, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
			ProviderTools: []schema.ProviderTool{pt}}, false)
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	_, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
		ProviderTools: []schema.ProviderTool{{Kind: "image_generation"}}}, false)
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("unknown kind: err = %v, want ErrUnsupported", err)
	}
}

// TestProviderTools_SearchRoundTrip checks that a search reply decodes
// into provider tool parts and cited text, and that the next request
// sends those blocks back exactly as the API returned them.
func TestProviderTools_SearchRoundTrip(t *testing.T) {
	t.Parallel()
	var reqs []map[string]json.RawMessage
	p := newTestProvider(t, captureServer(t, searchResponse, &reqs))
	tools := []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	msgs := make([]schema.Message, 0, 3)
	msgs = append(msgs, schema.UserMessage("latest Go?"))
	resp, err := p.Generate(context.Background(), provider.Request{Model: "m", Messages: msgs, ProviderTools: tools})
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 4 {
		t.Fatalf("content = %+v, want 4 parts", c)
	}
	call, result := c[1].ProviderTool, c[2].ProviderTool
	if c[1].Type != schema.ContentTypeProviderToolCall || call.ID != "srvtoolu_1" || call.Kind != schema.ProviderToolWebSearch ||
		string(call.Input) != `{"query": "go release"}` {
		t.Errorf("call = %+v", call)
	}
	if c[2].Type != schema.ContentTypeProviderToolResult || result.ID != "srvtoolu_1" || result.Kind != schema.ProviderToolWebSearch ||
		len(result.Sources) != 1 || result.Sources[0] != (schema.Source{URL: "https://go.dev/doc/go1.27", Title: "Go 1.27"}) {
		t.Errorf("result = %+v", result)
	}
	g := c[3].Grounding
	if g == nil || len(g.Citations) != 1 || g.Citations[0].URL != "https://go.dev/doc/go1.27" || g.Citations[0].CitedText != "Go 1.27 is released" {
		t.Errorf("grounding = %+v", g)
	}
	if resp.Message.Text() != "I'll search.Go 1.27 is out." {
		t.Errorf("Text() = %q", resp.Message.Text())
	}
	if resp.Usage.WebSearches != 1 {
		t.Errorf("WebSearches = %d", resp.Usage.WebSearches)
	}

	msgs = append(msgs, resp.Message, schema.UserMessage("and before it?"))
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m", Messages: msgs, ProviderTools: tools}); err != nil {
		t.Fatal(err)
	}
	var sent []struct {
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(reqs[1]["messages"], &sent); err != nil {
		t.Fatal(err)
	}
	var want struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal([]byte(searchResponse), &want); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 3 || len(sent[1].Content) != len(want.Content) {
		t.Fatalf("sent messages = %s", reqs[1]["messages"])
	}
	for i := range want.Content {
		if !jsonEqual(t, sent[1].Content[i], want.Content[i]) {
			t.Errorf("block %d sent back as %s\nwant %s", i, sent[1].Content[i], want.Content[i])
		}
	}
}

func TestProviderTools_ResultShapes(t *testing.T) {
	t.Parallel()
	body := `{"id":"m","type":"message","role":"assistant","model":"x","stop_reason":"end_turn",
	 "container":{"id":"container_1","expires_at":"2026-12-14T00:00:00Z"},
	 "usage":{"input_tokens":1,"output_tokens":1},
	 "content":[
	  {"type":"server_tool_use","id":"s1","name":"web_search","input":{"query":"x"}},
	  {"type":"web_search_tool_result","tool_use_id":"s1","content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}},
	  {"type":"server_tool_use","id":"s2","name":"web_fetch","input":{"url":"https://go.dev"}},
	  {"type":"web_fetch_tool_result","tool_use_id":"s2","content":{"type":"web_fetch_result","url":"https://go.dev",
	    "content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Go"},"title":"The Go Programming Language"},
	    "retrieved_at":"2026-12-14T00:00:00Z"}},
	  {"type":"server_tool_use","id":"s3","name":"bash_code_execution","input":{"command":"echo hi"}},
	  {"type":"bash_code_execution_tool_result","tool_use_id":"s3","content":{"type":"bash_code_execution_result","stdout":"hi\n","stderr":"","return_code":0,"content":[]}},
	  {"type":"text","text":"Per the page, it is Go.","citations":[{"type":"char_location","document_index":0,"document_title":"The Go Programming Language","start_char_index":0,"end_char_index":2,"cited_text":"Go"}]}
	 ]}`
	var reqs []map[string]json.RawMessage
	p := newTestProvider(t, captureServer(t, body, &reqs))
	resp, err := p.Generate(context.Background(), provider.Request{Model: "m",
		Messages: []schema.Message{schema.UserMessage("q")}, ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}})
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 7 {
		t.Fatalf("content = %+v", c)
	}
	if e := c[1].ProviderTool; e.Error != "max_uses_exceeded" || e.Kind != schema.ProviderToolWebSearch {
		t.Errorf("search error = %+v", e)
	}
	if f := c[3].ProviderTool; f.Kind != schema.ProviderToolWebFetch || len(f.Sources) != 1 ||
		f.Sources[0] != (schema.Source{URL: "https://go.dev", Title: "The Go Programming Language"}) {
		t.Errorf("fetch = %+v", f)
	}
	if x := c[5].ProviderTool; x.Kind != schema.ProviderToolCodeExecution || x.Name != "bash_code_execution" ||
		x.Output != "hi\n" || x.Container != "container_1" {
		t.Errorf("code execution = %+v", x)
	}
	if g := c[6].Grounding; g == nil || len(g.Citations) != 1 || g.Citations[0].Title != "The Go Programming Language" {
		t.Errorf("document citation = %+v", g)
	}

	// The next request names the container the conversation used.
	msgs := []schema.Message{schema.UserMessage("q"), resp.Message, schema.UserMessage("more")}
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m", Messages: msgs,
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolCodeExecution}}}); err != nil {
		t.Fatal(err)
	}
	if got := string(reqs[1]["container"]); got != `"container_1"` {
		t.Errorf("container = %s, want \"container_1\"", got)
	}
}

func TestProviderTools_PauseTurn(t *testing.T) {
	t.Parallel()
	if got := normalizeStopReason("pause_turn"); got != schema.StopReasonPauseTurn {
		t.Errorf("pause_turn maps to %q", got)
	}
}

// TestProviderTools_ForeignPartsLeftOut checks that provider tool parts
// and citations another adapter produced are not sent to Anthropic, and
// that the text of a cited part still is.
func TestProviderTools_ForeignPartsLeftOut(t *testing.T) {
	t.Parallel()
	cited := schema.TextPart("Go 1.27 is out.")
	cited.Grounding = &schema.Grounding{Provider: "google", Citations: []schema.Citation{{URL: "https://go.dev"}}, Raw: json.RawMessage(`{}`)}
	out, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{
		schema.UserMessage("q"),
		{Role: schema.RoleAssistant, Content: []schema.ContentPart{
			schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "x", Kind: schema.ProviderToolWebSearch, Provider: "google", Raw: json.RawMessage(`{"type":"x"}`)}),
			cited,
		}},
		schema.UserMessage("more"),
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Messages[1])
	if string(b) != `{"role":"assistant","content":[{"type":"text","text":"Go 1.27 is out."}]}` {
		t.Errorf("assistant turn = %s", b)
	}
}

// TestProviderTools_CacheControlOnRawBlock checks that a cache breakpoint
// on an assistant turn ending in a server tool block is kept.
func TestProviderTools_CacheControlOnRawBlock(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"type":"web_search_tool_result","tool_use_id":"s1","content":[]}`)
	out, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{
		schema.UserMessage("q"),
		{Role: schema.RoleAssistant, CacheControl: &schema.CacheControl{Type: "ephemeral"}, Content: []schema.ContentPart{
			schema.ProviderToolResultPart(schema.ProviderToolContent{ID: "s1", Provider: providerName, Raw: raw}),
		}},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Messages[1].Content[0])
	if !jsonEqual(t, b, []byte(`{"type":"web_search_tool_result","tool_use_id":"s1","content":[],"cache_control":{"type":"ephemeral"}}`)) {
		t.Errorf("block = %s", b)
	}
}

// TestProviderTools_Stream checks that a streamed search reply ends with
// the same content a non-streamed one decodes to, and that the server
// tool's input does not surface as a client tool call.
func TestProviderTools_Stream(t *testing.T) {
	t.Parallel()
	events := []string{
		`event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"claude-x","usage":{"input_tokens":10,"output_tokens":1}}}`,
		`event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`,
		`event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":"}}`,
		`event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"go release\"}"}}`,
		`event: content_block_stop
data: {"type":"content_block_stop","index":0}`,
		`event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://go.dev/doc/go1.27","title":"Go 1.27","encrypted_content":"ENC1"}]}}`,
		`event: content_block_stop
data: {"type":"content_block_stop","index":1}`,
		`event: content_block_start
data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":"","citations":[]}}`,
		`event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://go.dev/doc/go1.27","title":"Go 1.27","encrypted_index":"IDX1","cited_text":"Go 1.27 is released"}}}`,
		`event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Go 1.27 is out."}}`,
		`event: content_block_stop
data: {"type":"content_block_stop","index":2}`,
		`event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":20,"server_tool_use":{"web_search_requests":1}}}`,
		`event: message_stop
data: {"type":"message_stop"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join(events, "\n\n")+"\n\n")
	}))
	t.Cleanup(srv.Close)
	p := newTestProvider(t, srv)
	s := mustStream(t, p, provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}})
	defer func() { _ = s.Close() }()
	resp, err := provider.CollectStream(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Message.ToolCalls) != 0 {
		t.Errorf("server tool surfaced as client tool calls: %+v", resp.Message.ToolCalls)
	}
	c := resp.Message.Content
	if len(c) != 3 {
		t.Fatalf("content = %+v", c)
	}
	if call := c[0].ProviderTool; call == nil || !jsonEqual(t, call.Input, []byte(`{"query":"go release"}`)) ||
		!jsonEqual(t, call.Raw, []byte(`{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"go release"}}`)) {
		t.Errorf("call = %+v", c[0].ProviderTool)
	}
	if r := c[1].ProviderTool; r == nil || len(r.Sources) != 1 || !strings.Contains(string(r.Raw), "ENC1") {
		t.Errorf("result = %+v", c[1].ProviderTool)
	}
	if g := c[2].Grounding; c[2].Text != "Go 1.27 is out." || g == nil || len(g.Citations) != 1 || !strings.Contains(string(g.Raw), "IDX1") {
		t.Errorf("cited text = %+v", c[2])
	}
	if resp.Usage.WebSearches != 1 {
		t.Errorf("WebSearches = %d", resp.Usage.WebSearches)
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}

// TestStream_LargeProviderToolResult checks that a provider tool result
// too large for one ordinary line (a fetched PDF comes back whole, as
// base64, in its content_block_start event) streams as it generates.
func TestStream_LargeProviderToolResult(t *testing.T) {
	t.Parallel()
	data := strings.Repeat("A", 6<<20)
	result := `{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_2","content":{"type":"web_fetch_result","url":"https://example.com/paper.pdf",` +
		`"content":{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + data + `"}},"retrieved_at":"2025-08-25T10:30:02Z"}}`
	events := []string{
		`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_f","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`,
		`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_2","name":"web_fetch","input":{}}}`,
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"url\":\"https://example.com/paper.pdf\"}"}}`,
		`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
		`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":` + result + `}`,
		`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":1}`,
		`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"The paper says X."}}`,
		`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":2}`,
		`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join(events, "\n\n")+"\n\n")
	}))
	t.Cleanup(srv.Close)
	resp, err := provider.CollectStream(context.Background(), mustStream(t, newTestProvider(t, srv), provider.Request{
		Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebFetch}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 3 || c[1].ProviderTool == nil || len(c[1].ProviderTool.Raw) < 6<<20 || c[2].Text != "The paper says X." {
		t.Fatalf("content = %d parts", len(c))
	}
}

// TestProviderTools_PausedCodeExecutionKeepsContainer checks that a
// paused turn whose code execution has not run yet still sends its
// container back with the continuation.
func TestProviderTools_PausedCodeExecutionKeepsContainer(t *testing.T) {
	t.Parallel()
	body := `{"id":"m","type":"message","role":"assistant","model":"x","stop_reason":"pause_turn",
	 "container":{"id":"container_9","expires_at":"2026-12-14T00:00:00Z"},
	 "usage":{"input_tokens":1,"output_tokens":1},
	 "content":[
	  {"type":"text","text":"Running it."},
	  {"type":"server_tool_use","id":"s1","name":"bash_code_execution","input":{"command":"python3 big.py"}}
	 ]}`
	var reqs []map[string]json.RawMessage
	p := newTestProvider(t, captureServer(t, body, &reqs))
	tools := []schema.ProviderTool{{Kind: schema.ProviderToolCodeExecution}}
	q := schema.UserMessage("q")
	resp, err := p.Generate(context.Background(), provider.Request{Model: "m", Messages: []schema.Message{q}, ProviderTools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != schema.StopReasonPauseTurn {
		t.Fatalf("stop = %s", resp.StopReason)
	}
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m",
		Messages: []schema.Message{q, resp.Message}, ProviderTools: tools}); err != nil {
		t.Fatal(err)
	}
	if got := string(reqs[1]["container"]); got != `"container_9"` {
		t.Errorf("continuation container = %s, want \"container_9\"", got)
	}
}
