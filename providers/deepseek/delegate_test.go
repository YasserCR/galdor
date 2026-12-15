package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// fakeDeepSeek answers the adapter's requests in a search-through-a-
// function exchange. A request declaring deepseek_web_search is a search
// request; any other is a model turn, answered from turns in order. It
// streams when the request asks to.
type fakeDeepSeek struct {
	t     *testing.T
	turns []string // model turns: assistant messages as JSON

	mu       sync.Mutex
	main     []map[string]any
	searches []map[string]any
}

const searchReply = `{"role":"assistant","content":"Go 1.27.5 is the latest.","annotations":[{"type":"url_citation","url_citation":{"url":"https://go.dev/doc/devel/release","title":"Release History","start_index":0,"end_index":24}}]}`

func (f *fakeDeepSeek) provider() *Provider {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(b, &req); err != nil {
			f.t.Errorf("request is not JSON: %s", b)
			return
		}
		f.mu.Lock()
		var msg string
		usage := `{"prompt_tokens":10,"completion_tokens":2}`
		if declares(req, "deepseek_web_search") {
			f.searches = append(f.searches, req)
			msg = searchReply
			usage = `{"prompt_tokens":100,"completion_tokens":5,"server_tool_use":{"tool_search":2}}`
		} else {
			f.main = append(f.main, req)
			i := len(f.main) - 1
			if i >= len(f.turns) {
				i = len(f.turns) - 1
			}
			msg = f.turns[i]
		}
		f.mu.Unlock()
		if req["stream"] == true {
			_, _ = io.WriteString(w, streamed(msg, usage))
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"r","model":"deepseek-flash","choices":[{"index":0,"message":%s,"finish_reason":"stop"}],"usage":%s}`, msg, usage)
	}))
	f.t.Cleanup(srv.Close)
	p, err := New(Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// streamed turns an assistant message into the chunks DeepSeek streams.
func streamed(msg, usage string) string {
	var m wireMessage
	_ = json.Unmarshal([]byte(msg), &m)
	var text string
	_ = json.Unmarshal(m.Content, &text)
	var frames []string
	if text != "" {
		c, _ := json.Marshal(text)
		frames = append(frames, fmt.Sprintf(`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"content":%s}}]}`, c))
	}
	for i, tc := range m.ToolCalls {
		args, _ := json.Marshal(tc.Function.Arguments)
		frames = append(frames, fmt.Sprintf(`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"tool_calls":[{"index":%d,"id":%q,"type":"function","function":{"name":%q,"arguments":""}}]}}]}`, i, tc.ID, tc.Function.Name),
			fmt.Sprintf(`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"tool_calls":[{"index":%d,"function":{"arguments":%s}}]}}]}`, i, args))
	}
	finish := "stop"
	if len(m.ToolCalls) > 0 {
		finish = "tool_calls"
	}
	frames = append(frames, fmt.Sprintf(`{"id":"r","model":"deepseek-flash","choices":[{"delta":{},"finish_reason":%q}],"usage":%s}`, finish, usage), `[DONE]`)
	return sse(frames...)
}

func declares(req map[string]any, typ string) bool {
	tools, _ := req["tools"].([]any)
	for _, t := range tools {
		if m, _ := t.(map[string]any); m["type"] == typ {
			return true
		}
	}
	return false
}

func functionNames(req map[string]any) []string {
	var out []string
	tools, _ := req["tools"].([]any)
	for _, t := range tools {
		m, _ := t.(map[string]any)
		if f, ok := m["function"].(map[string]any); ok {
			out = append(out, f["name"].(string))
		}
	}
	return out
}

const (
	turnSearch    = `{"role":"assistant","content":"","tool_calls":[{"id":"call_s","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"latest go release\"}"}}]}`
	turnMixed     = `{"role":"assistant","content":"","tool_calls":[{"id":"call_t","type":"function","function":{"name":"local_time","arguments":"{\"city\":\"Lima\"}"}},{"id":"call_s","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"latest go release\"}"}}]}`
	turnAnswer    = `{"role":"assistant","content":"Go 1.27.5 is out."}`
	turnAnswerAlt = `{"role":"assistant","content":"Done."}`
)

func mixedRequest() provider.Request {
	return provider.Request{
		Model:         "deepseek-flash",
		Messages:      []schema.Message{schema.UserMessage("time in Lima and the latest Go release")},
		Tools:         []schema.ToolDef{{Name: "local_time", Schema: json.RawMessage(`{"type":"object"}`)}},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}, {Kind: schema.ProviderToolWebFetch}},
	}
}

func TestDelegatedSearch(t *testing.T) {
	f := &fakeDeepSeek{t: t, turns: []string{turnSearch, turnAnswer}}
	resp, err := f.provider().Generate(context.Background(), mixedRequest())
	if err != nil {
		t.Fatal(err)
	}

	// The model turns declare the search as a function next to the
	// caller's, keep URL reading native, and do not turn thinking on.
	if len(f.main) != 2 || len(f.searches) != 1 {
		t.Fatalf("%d model turns and %d searches, want 2 and 1", len(f.main), len(f.searches))
	}
	first := f.main[0]
	if got := functionNames(first); strings.Join(got, ",") != "local_time,web_search" {
		t.Errorf("functions = %v", got)
	}
	if declares(first, "deepseek_web_search") || !declares(first, "deepseek_read_url") {
		t.Errorf("model turn tools = %v", first["tools"])
	}
	if th := first["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Errorf("thinking = %v", th)
	}

	// The search request holds only web search and asks to search.
	s := f.searches[0]
	if tools := s["tools"].([]any); len(tools) != 1 {
		t.Errorf("search request tools = %v", tools)
	}
	msgs := s["messages"].([]any)
	if c := msgs[0].(map[string]any)["content"].(string); !strings.HasPrefix(c, "Search the web for: latest go release") {
		t.Errorf("search request asks %q", c)
	}

	// The second turn has the search call and its result.
	hist := f.main[1]["messages"].([]any)
	if len(hist) != 3 {
		t.Fatalf("second turn history has %d messages, want 3", len(hist))
	}
	result := hist[2].(map[string]any)
	if result["role"] != "tool" || result["tool_call_id"] != "call_s" ||
		!strings.Contains(result["content"].(string), `"answer":"Go 1.27.5 is the latest."`) ||
		!strings.Contains(result["content"].(string), "https://go.dev/doc/devel/release") {
		t.Errorf("search result message = %v", result)
	}

	// The caller sees the search as provider tool parts, then the answer.
	c := resp.Message.Content
	if len(c) != 3 || c[0].Type != schema.ContentTypeProviderToolCall || c[1].Type != schema.ContentTypeProviderToolResult {
		t.Fatalf("content = %+v", c)
	}
	if string(c[0].ProviderTool.Input) != `{"query":"latest go release"}` || c[0].ProviderTool.Kind != schema.ProviderToolWebSearch {
		t.Errorf("call part = %+v", c[0].ProviderTool)
	}
	if src := c[1].ProviderTool.Sources; len(src) != 1 || src[0].URL != "https://go.dev/doc/devel/release" || src[0].Title != "Release History" {
		t.Errorf("result sources = %+v", src)
	}
	if resp.Message.Text() != "Go 1.27.5 is out." || len(resp.Message.ToolCalls) != 0 || resp.StopReason != schema.StopReasonEndTurn {
		t.Errorf("reply = %q calls %v stop %s", resp.Message.Text(), resp.Message.ToolCalls, resp.StopReason)
	}
	if u := resp.Usage; u.InputTokens != 120 || u.OutputTokens != 9 || u.WebSearches != 2 {
		t.Errorf("usage = %+v, want the turns and the search added", u)
	}

	// The reply goes back as it ran: the search turn, its result, then
	// the answer.
	wms, err := messageToWire(resp.Message)
	if err != nil {
		t.Fatal(err)
	}
	if len(wms) != 3 {
		t.Fatalf("echo has %d messages, want 3", len(wms))
	}
	for i := range 2 {
		got, _ := json.Marshal(wms[i])
		want, _ := json.Marshal(hist[i+1])
		if !jsonEqual(t, got, want) {
			t.Errorf("echo message %d:\n got %s\nwant %s", i, got, want)
		}
	}
	var text string
	_ = json.Unmarshal(wms[2].Content, &text)
	if wms[2].Role != "assistant" || text != "Go 1.27.5 is out." || len(wms[2].ToolCalls) != 0 {
		t.Errorf("echoed answer = %+v", wms[2])
	}
}

func TestDelegatedSearchWithFunctionCall(t *testing.T) {
	f := &fakeDeepSeek{t: t, turns: []string{turnMixed}}
	resp, err := f.provider().Generate(context.Background(), mixedRequest())
	if err != nil {
		t.Fatal(err)
	}
	// The search ran; the caller's function call ends the reply.
	if len(f.main) != 1 || len(f.searches) != 1 {
		t.Fatalf("%d model turns and %d searches, want 1 and 1", len(f.main), len(f.searches))
	}
	if resp.StopReason != schema.StopReasonToolUse || len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].Name != "local_time" {
		t.Fatalf("stop %s calls %+v", resp.StopReason, resp.Message.ToolCalls)
	}
	if len(resp.Message.Content) != 2 {
		t.Errorf("content = %+v", resp.Message.Content)
	}

	// Back in the history: the turn with both calls and the search
	// result, then the caller's function result.
	next := mixedRequest()
	next.Messages = append(next.Messages, resp.Message, schema.ToolResultMessage("call_t", `{"time":"14:05"}`))
	w, err := buildRequest(next, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Messages) != 4 {
		t.Fatalf("history has %d messages, want 4", len(w.Messages))
	}
	a, r1, r2 := w.Messages[1], w.Messages[2], w.Messages[3]
	if a.Role != "assistant" || len(a.ToolCalls) != 2 || r1.ToolCallID != "call_s" || r2.ToolCallID != "call_t" {
		t.Errorf("history = %+v", w.Messages[1:])
	}
}

func TestDelegatedSearchStream(t *testing.T) {
	f := &fakeDeepSeek{t: t, turns: []string{turnSearch, turnAnswer}}
	s, err := f.provider().Stream(context.Background(), mixedRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var starts, stops int
	var text strings.Builder
	var last provider.Event
	for {
		ev, err := s.Recv(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch ev.Type {
		case provider.EventMessageStart:
			starts++
		case provider.EventMessageStop:
			stops++
			last = ev
		case provider.EventContentDelta:
			text.WriteString(ev.ContentDelta)
		case provider.EventToolCallDelta:
			t.Errorf("search function call reached the caller: %+v", ev.ToolCallDelta)
		}
	}
	if starts != 1 || stops != 1 {
		t.Errorf("%d starts and %d stops, want one each", starts, stops)
	}
	if text.String() != "Go 1.27.5 is out." {
		t.Errorf("streamed text = %q", text.String())
	}
	if last.Message == nil || len(last.Message.Content) != 3 || last.StopReason != schema.StopReasonEndTurn {
		t.Fatalf("stop event = %+v", last)
	}
	if u := last.Usage; u.InputTokens != 120 || u.WebSearches != 2 {
		t.Errorf("usage = %+v", u)
	}
	if hist := f.main[1]["messages"].([]any); len(hist) != 3 {
		t.Errorf("second turn history has %d messages, want 3", len(hist))
	}
}

func TestDelegatedSearchStreamWithFunctionCall(t *testing.T) {
	f := &fakeDeepSeek{t: t, turns: []string{turnMixed}}
	s, err := f.provider().Stream(context.Background(), mixedRequest())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := provider.CollectStream(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != schema.StopReasonToolUse || len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].Name != "local_time" {
		t.Fatalf("stop %s calls %+v", resp.StopReason, resp.Message.ToolCalls)
	}
	if string(resp.Message.ToolCalls[0].Arguments) != `{"city":"Lima"}` || len(resp.Message.Content) != 2 {
		t.Errorf("reply = %+v", resp.Message)
	}
}

func TestSearchRoundLimit(t *testing.T) {
	f := &fakeDeepSeek{t: t, turns: []string{turnSearch}}
	_, err := f.provider().Generate(context.Background(), mixedRequest())
	if !errors.Is(err, provider.ErrServer) {
		t.Fatalf("err = %v, want ErrServer", err)
	}
	// Past the limit the model is told to answer, without searching.
	if len(f.searches) != maxSearchRounds {
		t.Errorf("%d searches ran, want %d", len(f.searches), maxSearchRounds)
	}
	hist := f.main[len(f.main)-1]["messages"].([]any)
	if c := hist[len(hist)-1].(map[string]any)["content"].(string); !strings.Contains(c, "search_limit_reached") {
		t.Errorf("last search result = %q", c)
	}
}

func TestRequiredToolChoiceAfterSearch(t *testing.T) {
	f := &fakeDeepSeek{t: t, turns: []string{turnSearch, turnAnswerAlt}}
	req := mixedRequest()
	req.ToolChoice = provider.ToolChoiceRequired
	if _, err := f.provider().Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	// The search call met the forced choice; the next turn may answer.
	if f.main[0]["tool_choice"] != "required" || f.main[1]["tool_choice"] != "auto" {
		t.Errorf("tool_choice = %v then %v", f.main[0]["tool_choice"], f.main[1]["tool_choice"])
	}
}

func TestSearchFunctionNameClash(t *testing.T) {
	req := mixedRequest()
	req.Tools = append(req.Tools, schema.ToolDef{Name: searchFuncName, Schema: json.RawMessage(`{"type":"object"}`)})
	if _, err := buildRequest(req, false); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Errorf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestSearchAloneStaysNative(t *testing.T) {
	req := mixedRequest()
	req.Tools = nil
	w, err := buildRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(w)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if !declares(m, "deepseek_web_search") || len(functionNames(m)) != 0 {
		t.Errorf("tools = %v", m["tools"])
	}
}
