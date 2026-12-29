package deepseek

import (
	"bytes"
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

// server answers every request with status and body, and hands the
// request body it got to the test.
func server(t *testing.T, status int, body string, got *[]byte) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if a := r.Header.Get("authorization"); a != "Bearer k" {
			t.Errorf("authorization = %q", a)
		}
		b, _ := io.ReadAll(r.Body)
		if got != nil {
			*got = b
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	p, err := New(Config{APIKey: "k", BaseURL: srv.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("request is not JSON: %v\n%s", err, b)
	}
	return m
}

func TestNewRequiresKey(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New without APIKey succeeded")
	}
}

func TestThinking(t *testing.T) {
	search := []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	fn := []schema.ToolDef{{Name: "f", Schema: json.RawMessage(`{"type":"object"}`)}}
	for _, tc := range []struct {
		name   string
		req    provider.Request
		want   string
		effort string
	}{
		{"off by default", provider.Request{}, "disabled", ""},
		{"zero config is off", provider.Request{Reasoning: &provider.ReasoningConfig{}}, "disabled", ""},
		{"on", provider.Request{Reasoning: &provider.ReasoningConfig{Enabled: true}}, "enabled", ""},
		{"on with effort", provider.Request{Reasoning: &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortMax}}, "enabled", "max"},
		{"web search alone keeps it off", provider.Request{ProviderTools: search}, "disabled", ""},
		{"functions alone keep it off", provider.Request{Tools: fn}, "disabled", ""},
		{"functions with web search keep it off", provider.Request{Tools: fn, ProviderTools: search}, "disabled", ""},
		{"functions with URL reading keep it off", provider.Request{Tools: fn,
			ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebFetch}}}, "disabled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.Model = "deepseek-flash"
			w, err := buildRequest(tc.req, false)
			if err != nil {
				t.Fatal(err)
			}
			if w.Thinking == nil || w.Thinking.Type != tc.want || w.Effort != tc.effort {
				t.Errorf("thinking = %+v effort %q, want %s effort %q", w.Thinking, w.Effort, tc.want, tc.effort)
			}
		})
	}
}

func TestToolChoiceRequiredInThinkingMode(t *testing.T) {
	fn := []schema.ToolDef{{Name: "f", Schema: json.RawMessage(`{"type":"object"}`)}}
	req := provider.Request{Model: "m", Tools: fn, ToolChoice: provider.ToolChoiceRequired}
	w, _ := buildRequest(req, false)
	if string(w.ToolChoice) != `"required"` {
		t.Errorf("without thinking: tool_choice = %s", w.ToolChoice)
	}
	req.Reasoning = &provider.ReasoningConfig{Enabled: true}
	w, _ = buildRequest(req, false)
	if string(w.ToolChoice) != `"auto"` {
		t.Errorf("thinking mode rejects required; tool_choice = %s", w.ToolChoice)
	}
}

func TestRequestShape(t *testing.T) {
	var got []byte
	p := server(t, 200, `{"id":"r1","model":"deepseek-flash","choices":[{"message":{"role":"assistant","content":"{}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":8}}`, &got)
	mt := 50
	resp, err := p.Generate(context.Background(), provider.Request{
		Model:     "deepseek-flash",
		MaxTokens: &mt,
		Messages: []schema.Message{
			schema.SystemMessage("be brief"),
			{Role: schema.RoleUser, Content: []schema.ContentPart{
				schema.TextPart("what is this?"),
				schema.ImagePartData([]byte{1, 2}, "image/png"),
			}},
		},
		ResponseFormat: &provider.ResponseFormat{Type: provider.ResponseFormatJSONSchema, Schema: json.RawMessage(`{"type":"object"}`)},
		Metadata:       map[string]string{"user_id": "u_1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, got)
	if m["user_id"] != "u_1" || m["max_tokens"] != float64(50) {
		t.Errorf("user_id / max_tokens = %v / %v", m["user_id"], m["max_tokens"])
	}
	if rf := m["response_format"].(map[string]any); rf["type"] != "json_object" {
		t.Errorf("response_format = %v", rf)
	}
	msgs := m["messages"].([]any)
	first := msgs[0].(map[string]any)
	if first["role"] != "system" || !strings.Contains(first["content"].(string), `{"type":"object"}`) {
		t.Errorf("the schema should lead as a system message, got %v", first)
	}
	user := msgs[2].(map[string]any)["content"].([]any)
	img := user[1].(map[string]any)["image_url"].(map[string]any)["url"]
	if img != "data:image/png;base64,AQI=" {
		t.Errorf("image url = %v", img)
	}
	if resp.Usage.InputTokens != 10 || resp.Usage.CacheReadTokens != 8 || resp.StopReason != schema.StopReasonEndTurn {
		t.Errorf("usage %+v stop %s", resp.Usage, resp.StopReason)
	}
}

func TestWebToolDeclarations(t *testing.T) {
	w, err := buildRequest(provider.Request{Model: "m", ProviderTools: []schema.ProviderTool{
		{Kind: schema.ProviderToolWebSearch},
		{Kind: schema.ProviderToolWebFetch},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(w.Tools)
	if string(b) != `[{"type":"deepseek_web_search"},{"type":"deepseek_read_url"}]` {
		t.Errorf("tools = %s", b)
	}
	for _, tc := range []struct {
		pt   schema.ProviderTool
		want error
	}{
		{schema.ProviderTool{Kind: schema.ProviderToolCodeExecution}, provider.ErrUnsupported},
		{schema.ProviderTool{}, provider.ErrInvalidRequest},
		{schema.ProviderTool{Kind: schema.ProviderToolWebSearch, Native: json.RawMessage(`{"x":1}`)}, provider.ErrInvalidRequest},
	} {
		if _, err := buildRequest(provider.Request{Model: "m", ProviderTools: []schema.ProviderTool{tc.pt}}, false); !errors.Is(err, tc.want) {
			t.Errorf("%+v: err = %v, want %v", tc.pt, err, tc.want)
		}
	}
}

// replyWithSteps is a reply in the shape DeepSeek returns: two steps of
// web tool calls, the first with two calls and thinking, and an answer
// in Spanish whose citation indices count code points.
const replyWithSteps = `{"id":"r2","model":"deepseek-flash","choices":[{"finish_reason":"tool_calls","message":{
 "role":"assistant",
 "content":"Según go.dev, la versión más reciente es go1.27.5.",
 "reasoning_content":"Now I answer.",
 "server_tool_calls":[
  {"index":0,"reasoning_content":"Search first.","calls":[
   {"index":0,"id":"srvtoolu_ds_00_a","type":"deepseek_web_search","kind":"deep_search","action":{"type":"search","queries":["go release"]},"status":"completed","sources":[{"type":"url","url":"https://go.dev/doc/devel/release","title":"Release History","snippet":"go1.27.5"}]},
   {"index":1,"id":"srvtoolu_ds_00_b","type":"deepseek_web_search","kind":"deep_search","action":{"type":"open_page","url":"https://go.dev/dl"},"status":"failed","error":"unavailable"}]},
  {"index":1,"reasoning_content":"Read it.","calls":[
   {"index":0,"id":"srvtoolu_rl_01_a","type":"deepseek_read_url","kind":"read_link","action":{"type":"read_link","url":"https://go.dev/dl"},"status":"completed","page":{"url":"https://go.dev/dl","title":"Downloads"},"signature":"sig=="}]}],
 "annotations":[{"type":"url_citation","url_citation":{"url":"https://go.dev/doc/devel/release","title":"Release History","start_index":0,"end_index":12}},
                {"type":"url_citation","url_citation":{"url":"https://go.dev/dl","title":"https://go.dev/dl","start_index":14,"end_index":49}}],
 "tool_calls":[{"id":"call_1","type":"function","function":{"name":"local_time","arguments":"{\"city\":\"Lima\"}"}}]}}],
 "usage":{"prompt_tokens":100,"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":7},"server_tool_use":{"tool_search":1,"tool_fetch":1,"tool_image_search":0}}}`

func TestRoundTrip(t *testing.T) {
	p := server(t, 200, replyWithSteps, nil)
	resp, err := p.Generate(context.Background(), provider.Request{Model: "deepseek-flash", Messages: []schema.Message{schema.UserMessage("q")}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != schema.StopReasonToolUse || resp.Usage.WebSearches != 1 || resp.Usage.ReasoningTokens != 7 {
		t.Errorf("stop %s usage %+v", resp.StopReason, resp.Usage)
	}
	c := resp.Message.Content
	if len(c) != 5 {
		t.Fatalf("want 3 calls, thinking and text, got %d parts: %+v", len(c), c)
	}
	search, failed, read := c[0].ProviderTool, c[1].ProviderTool, c[2].ProviderTool
	if search.Kind != schema.ProviderToolWebSearch || search.ID != "srvtoolu_ds_00_a" || len(search.Sources) != 1 ||
		string(search.Input) != `{"type":"search","queries":["go release"]}` {
		t.Errorf("search = %+v", search)
	}
	if failed.Error != "unavailable" || len(failed.Sources) != 0 {
		t.Errorf("failed = %+v", failed)
	}
	if read.Kind != schema.ProviderToolWebFetch || len(read.Sources) != 1 || read.Sources[0].Title != "Downloads" {
		t.Errorf("read = %+v", read)
	}
	if c[3].Type != schema.ContentTypeThinking || c[3].Text != "Now I answer." {
		t.Errorf("part 3 = %+v", c[3])
	}
	text := c[4]
	g := text.Grounding
	if g == nil || len(g.Citations) != 2 {
		t.Fatalf("grounding = %+v", g)
	}
	if got := text.Text[g.Citations[0].Start:g.Citations[0].End]; got != "Según go.dev" {
		t.Errorf("first citation spans %q", got)
	}
	if got := text.Text[g.Citations[1].Start:g.Citations[1].End]; got != "la versión más reciente es go1.27.5" {
		t.Errorf("second citation spans %q", got)
	}
	if g.Citations[1].Title != "" {
		t.Errorf("a title that repeats the URL should be dropped, got %q", g.Citations[1].Title)
	}
	if len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].Name != "local_time" {
		t.Errorf("tool calls = %+v", resp.Message.ToolCalls)
	}

	// The reply goes back with its steps exactly as DeepSeek sent them,
	// its thinking and its function call.
	wms, err := messageToWire(resp.Message)
	if err != nil {
		t.Fatal(err)
	}
	if len(wms) != 1 {
		t.Fatalf("got %d messages, want 1", len(wms))
	}
	wm := wms[0]
	var orig struct {
		Choices []struct {
			Message struct {
				ServerToolCalls json.RawMessage `json:"server_tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	_ = json.Unmarshal([]byte(replyWithSteps), &orig)
	echoed, _ := json.Marshal(wm.ServerToolCalls)
	if !jsonEqual(t, echoed, orig.Choices[0].Message.ServerToolCalls) {
		t.Errorf("server_tool_calls changed on the way back:\n got %s\nwant %s", echoed, orig.Choices[0].Message.ServerToolCalls)
	}
	if wm.ReasoningContent != "Now I answer." || len(wm.ToolCalls) != 1 || wm.Annotations != nil {
		t.Errorf("echo = %+v", wm)
	}
	var content string
	_ = json.Unmarshal(wm.Content, &content)
	if content != text.Text {
		t.Errorf("content = %q", content)
	}
}

func TestForeignPartsLeftOut(t *testing.T) {
	m := schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "x", Kind: schema.ProviderToolWebSearch, Provider: "anthropic", Raw: json.RawMessage(`{"type":"server_tool_use"}`)}),
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "y", Kind: schema.ProviderToolWebSearch, Provider: providerName}),
		schema.TextPart("hi"),
	}}
	wms, err := messageToWire(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(wms) != 1 {
		t.Fatalf("got %d messages, want 1", len(wms))
	}
	wm := wms[0]
	if len(wm.ServerToolCalls) != 0 {
		t.Errorf("parts from another provider, or without Raw, went out: %s", wm.ServerToolCalls)
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{401, `{"error":{"message":"Authentication Fails","type":"authentication_error"}}`, provider.ErrAuth},
		{402, `{"error":{"message":"Insufficient Balance"}}`, provider.ErrInvalidRequest},
		{429, `{"error":{"message":"Rate Limit Reached"}}`, provider.ErrRateLimited},
		{400, `{"error":{"message":"This model's maximum context length is 1000000 tokens"}}`, provider.ErrContextWindow},
		{503, `<html>overloaded</html>`, provider.ErrServer},
	} {
		p := server(t, tc.status, tc.body, nil)
		_, err := p.Generate(context.Background(), provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")}})
		if !errors.Is(err, tc.want) {
			t.Errorf("%d: err = %v, want %v", tc.status, err, tc.want)
		}
		var apiErr *provider.APIError
		if !errors.As(err, &apiErr) || apiErr.Message == "" || apiErr.Provider != providerName {
			t.Errorf("%d: APIError = %+v", tc.status, apiErr)
		}
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%v: %s", err, a)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xb, yb)
}

// TestCacheControlRejected checks that a cache-control hint, which
// DeepSeek has no way to honor, is rejected before any request is sent.
func TestCacheControlRejected(t *testing.T) {
	p := server(t, 500, `{}`, nil)
	msg := schema.UserMessage("q")
	msg.CacheControl = schema.EphemeralCache()
	req := provider.Request{Model: "m", Messages: []schema.Message{msg}}
	if _, err := p.Generate(context.Background(), req); !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("Generate err = %v, want ErrUnsupported", err)
	}
	if _, err := p.Stream(context.Background(), req); !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("Stream err = %v, want ErrUnsupported", err)
	}
}

// TestUserContent_BlankTextBesideImageIsOmitted checks that a text part
// with no text is not sent as {"type":"text"}, while text with content
// keeps its place beside the image.
func TestUserContent_BlankTextBesideImageIsOmitted(t *testing.T) {
	t.Parallel()
	img := schema.ImagePartData([]byte{1, 2}, "image/png")
	imgJSON := `{"type":"image_url","image_url":{"url":"data:image/png;base64,AQI="}}`
	cases := []struct {
		name  string
		parts []schema.ContentPart
		want  string
	}{
		{"empty text before the image", []schema.ContentPart{schema.TextPart(""), img}, "[" + imgJSON + "]"},
		{"white space beside the image", []schema.ContentPart{schema.TextPart(" \n\t"), img, schema.TextPart(" ")}, "[" + imgJSON + "]"},
		{"text kept verbatim and in order", []schema.ContentPart{schema.TextPart(" look "), img, schema.TextPart("and this")},
			`[{"type":"text","text":" look "},` + imgJSON + `,{"type":"text","text":"and this"}]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := userContent(c.parts)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Fatalf("content = %s, want %s", got, c.want)
			}
		})
	}
}
