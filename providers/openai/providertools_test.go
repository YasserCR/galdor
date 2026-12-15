package openai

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

// searchOutput is a Responses web search reply in the documented shape.
// The citation's indices count characters: "Según " has one character
// that takes two bytes.
const searchOutput = `{
  "id": "resp_1", "model": "gpt-x", "status": "completed",
  "output": [
    {"type": "web_search_call", "id": "ws_1", "status": "completed",
     "action": {"type": "search", "query": "go release", "sources": [{"type": "url", "url": "https://go.dev/dl/"}]}},
    {"type": "reasoning", "id": "rs_1", "summary": [], "encrypted_content": "ENC"},
    {"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": [
      {"type": "output_text", "text": "Según go.dev, Go 1.27.5. ([go.dev](https://go.dev/dl/))",
       "annotations": [{"type": "url_citation", "start_index": 25, "end_index": 55, "url": "https://go.dev/dl/", "title": "Downloads"}]}
    ]},
    {"type": "code_interpreter_call", "id": "ci_1", "status": "completed", "code": "print(1)",
     "container_id": "cntr_1", "outputs": [{"type": "logs", "logs": "1\n"}]}
  ],
  "usage": {"input_tokens": 10, "output_tokens": 5}
}`

func TestBuiltinTools_Declarations(t *testing.T) {
	t.Parallel()
	out, err := buildResponsesRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}, {Kind: schema.ProviderToolCodeExecution}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Tools)
	if string(b) != `[{"type":"web_search"},{"type":"code_interpreter","container":{"type":"auto"}}]` {
		t.Errorf("tools = %s", b)
	}
	if strings.Join(out.Include, ",") != "reasoning.encrypted_content,web_search_call.action.sources,code_interpreter_call.outputs" {
		t.Errorf("include = %v", out.Include)
	}
	_, err = buildResponsesRequest(provider.Request{Model: "m", ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebFetch}}}, false)
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("web fetch: err = %v, want ErrUnsupported", err)
	}
}

func TestBuiltinTools_ChatCompletionsRejects(t *testing.T) {
	t.Parallel()
	p, err := New(Config{APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Generate(context.Background(), provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}})
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("err = %v, want ErrUnsupported", err)
	}
}

// TestBuiltinTools_RoundTrip checks that built-in tool items decode into
// provider tool parts, citations into byte offsets, and that the next
// request sends the items back unchanged, in order.
func TestBuiltinTools_RoundTrip(t *testing.T) {
	t.Parallel()
	var bodies []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]json.RawMessage
		_ = json.Unmarshal(raw, &m)
		bodies = append(bodies, m)
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, searchOutput)
	}))
	t.Cleanup(srv.Close)
	p := newResponsesProvider(t, srv)
	tools := []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	resp, err := p.Generate(context.Background(), provider.Request{Model: "m",
		Messages: []schema.Message{schema.UserMessage("q")}, ProviderTools: tools})
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 4 {
		t.Fatalf("content = %+v", c)
	}
	if ws := c[0].ProviderTool; ws == nil || ws.Kind != schema.ProviderToolWebSearch || ws.ID != "ws_1" ||
		len(ws.Sources) != 1 || !jsonSame(ws.Input, `{"type":"search","query":"go release"}`) {
		t.Errorf("web search = %+v", c[0].ProviderTool)
	}
	if c[1].Type != schema.ContentTypeThinking || c[1].Signature != "ENC" {
		t.Errorf("reasoning = %+v", c[1])
	}
	cit := c[2].Grounding
	if cit == nil || len(cit.Citations) != 1 {
		t.Fatalf("grounding = %+v", cit)
	}
	if span := c[2].Text[cit.Citations[0].Start:cit.Citations[0].End]; span != "([go.dev](https://go.dev/dl/))" {
		t.Errorf("cited span = %q", span)
	}
	if ci := c[3].ProviderTool; ci == nil || ci.Kind != schema.ProviderToolCodeExecution || ci.Output != "1\n" ||
		ci.Container != "cntr_1" || !jsonSame(ci.Input, `{"code":"print(1)"}`) {
		t.Errorf("code interpreter = %+v", c[3].ProviderTool)
	}

	msgs := []schema.Message{schema.UserMessage("q"), resp.Message, schema.UserMessage("more")}
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m", Messages: msgs, ProviderTools: tools}); err != nil {
		t.Fatal(err)
	}
	var input []json.RawMessage
	if err := json.Unmarshal(bodies[1]["input"], &input); err != nil {
		t.Fatal(err)
	}
	var want struct {
		Output []json.RawMessage `json:"output"`
	}
	_ = json.Unmarshal([]byte(searchOutput), &want)
	if len(input) != 6 {
		t.Fatalf("input = %s", bodies[1]["input"])
	}
	if !jsonSame(input[1], string(want.Output[0])) || !jsonSame(input[4], string(want.Output[3])) {
		t.Errorf("built-in items not sent back unchanged:\n%s\n%s", input[1], input[4])
	}
	types := make([]string, 0, len(input))
	for _, it := range input {
		var h struct {
			Type string `json:"type"`
			Role string `json:"role"`
		}
		_ = json.Unmarshal(it, &h)
		types = append(types, h.Type+"/"+h.Role)
	}
	if got := strings.Join(types, " "); got != "/user web_search_call/ reasoning/ /assistant code_interpreter_call/ /user" {
		t.Errorf("input order = %s", got)
	}
}

func TestBuiltinTools_StreamTakesFinishedOutput(t *testing.T) {
	t.Parallel()
	var resp map[string]json.RawMessage
	_ = json.Unmarshal([]byte(searchOutput), &resp)
	completed, _ := json.Marshal(map[string]any{"type": "response.completed", "response": json.RawMessage(searchOutput)})
	events := []string{
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-x"}}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"web_search_call","id":"ws_1","status":"in_progress"}}`,
		`data: {"type":"response.output_text.delta","output_index":2,"delta":"Según go.dev, Go 1.27.5. ([go.dev](https://go.dev/dl/))"}`,
		"data: " + string(completed),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join(events, "\n\n")+"\n\n")
	}))
	t.Cleanup(srv.Close)
	p := newResponsesProvider(t, srv)
	s, err := p.Stream(context.Background(), provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	out, err := provider.CollectStream(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Message.Content) != 4 || out.Message.Content[0].ProviderTool == nil || out.Message.Content[2].Grounding == nil {
		t.Errorf("content = %+v", out.Message.Content)
	}
	if len(out.Message.ToolCalls) != 0 {
		t.Errorf("tool calls = %+v", out.Message.ToolCalls)
	}
}

func TestBuiltinTools_ForeignPartsLeftOut(t *testing.T) {
	t.Parallel()
	items, err := messageToItems(schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "s", Provider: "anthropic", Name: "web_search", Raw: json.RawMessage(`{"type":"server_tool_use"}`)}),
		schema.TextPart("answer"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(items)
	if string(b) != `[{"role":"assistant","content":"answer"}]` {
		t.Errorf("items = %s", b)
	}
}

func jsonSame(a json.RawMessage, b string) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}
