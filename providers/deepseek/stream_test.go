package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func sse(frames ...string) string {
	var b strings.Builder
	for _, f := range frames {
		b.WriteString("data: " + f + "\n\n")
	}
	return b.String()
}

func streamOf(t *testing.T, body string, got *[]byte) (*provider.Response, error) {
	t.Helper()
	p := server(t, 200, body, got)
	s, err := p.Stream(context.Background(), provider.Request{Model: "deepseek-flash", Messages: []schema.Message{schema.UserMessage("q")}})
	if err != nil {
		t.Fatal(err)
	}
	return provider.CollectStream(context.Background(), s)
}

func TestStreamPlain(t *testing.T) {
	var got []byte
	resp, err := streamOf(t, sse(
		`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"role":"assistant","reasoning_content":"Think"}}],"usage":null}`,
		`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"reasoning_content":"ing."}}],"usage":null}`,
		`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"content":"Hel"}}],"usage":null}`,
		`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"prompt_cache_hit_tokens":4}}`,
		`[DONE]`), &got)
	if err != nil {
		t.Fatal(err)
	}
	if m := decode(t, got); m["stream"] != true || m["stream_options"].(map[string]any)["include_usage"] != true {
		t.Errorf("stream flags = %v %v", m["stream"], m["stream_options"])
	}
	c := resp.Message.Content
	if len(c) != 2 || c[0].Text != "Thinking." || c[1].Text != "Hello" {
		t.Errorf("content = %+v", c)
	}
	if resp.Usage.CacheReadTokens != 4 || resp.StopReason != schema.StopReasonEndTurn || resp.ID != "r" {
		t.Errorf("usage %+v stop %s id %s", resp.Usage, resp.StopReason, resp.ID)
	}
}

func TestStreamWithStepsAndFunctionCall(t *testing.T) {
	steps := `[{"index":0,"calls":[{"index":0,"id":"srvtoolu_s_00","type":"deepseek_web_search","kind":"search","action":{"type":"search","queries":["go"]},"status":"completed","sources":[{"url":"https://go.dev","title":"Go"}]}]}]`
	notes := `[{"type":"url_citation","url_citation":{"url":"https://go.dev","title":"Go","start_index":0,"end_index":5}}]`
	resp, err := streamOf(t, sse(
		`{"id":"r","model":"deepseek-flash","choices":[{"delta":{"role":"assistant"},"server_tool_event":{"type":"call_started","step":0,"call":0}}]}`,
		`{"id":"r","choices":[{"delta":{"content":"Año: "}}]}`,
		`{"id":"r","choices":[{"delta":{"content":"2026."}}]}`,
		`{"id":"r","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_9","type":"function","function":{"name":"f","arguments":"{\"a\""}}]}}]}`,
		`{"id":"r","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}}]}`,
		`{"id":"r","choices":[{"delta":{"server_tool_calls":`+steps+`,"annotations":`+notes+`},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"server_tool_use":{"tool_search":1}}}`,
		`[DONE]`), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 2 || !c[0].IsProviderTool() || c[0].ProviderTool.ID != "srvtoolu_s_00" {
		t.Fatalf("content = %+v", c)
	}
	if c[1].Text != "Año: 2026." || c[1].Grounding == nil || c[1].Text[:c[1].Grounding.Citations[0].End] != "Año: " {
		t.Errorf("text = %+v", c[1])
	}
	if len(resp.Message.ToolCalls) != 1 || string(resp.Message.ToolCalls[0].Arguments) != `{"a":1}` {
		t.Errorf("tool calls = %+v", resp.Message.ToolCalls)
	}
	if resp.StopReason != schema.StopReasonToolUse || resp.Usage.WebSearches != 1 {
		t.Errorf("stop %s usage %+v", resp.StopReason, resp.Usage)
	}
	wms, _ := messageToWire(resp.Message)
	if len(wms) != 1 {
		t.Fatalf("got %d messages, want 1", len(wms))
	}
	echoed, _ := json.Marshal(wms[0].ServerToolCalls)
	if !jsonEqual(t, echoed, []byte(steps)) {
		t.Errorf("steps changed on the way back: %s", echoed)
	}
}

func TestStreamErrorChunk(t *testing.T) {
	_, err := streamOf(t, sse(
		`{"id":"r","choices":[{"delta":{"content":"par"}}]}`,
		`{"choices":[],"error":{"message":"generation failed","type":"server_error"}}`), nil)
	if !errors.Is(err, provider.ErrServer) || !strings.Contains(err.Error(), "generation failed") {
		t.Errorf("err = %v", err)
	}
}

func TestStreamWithoutDone(t *testing.T) {
	resp, err := streamOf(t, sse(`{"id":"r","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`), nil)
	if err != nil || resp.Message.Text() != "ok" || resp.StopReason != schema.StopReasonEndTurn {
		t.Errorf("resp %+v err %v", resp, err)
	}
}

func TestStreamNotAStream(t *testing.T) {
	_, err := streamOf(t, `{"error":{"message":"nope"}}`, nil)
	if err == nil || !strings.Contains(err.Error(), "without a stream") {
		t.Errorf("err = %v", err)
	}
}
