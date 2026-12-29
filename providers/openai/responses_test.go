package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func newResponsesProvider(t *testing.T, srv *httptest.Server) *Provider {
	t.Helper()
	p, err := New(Config{APIKey: "test-key", BaseURL: srv.URL, API: APIResponses})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNew_RejectsUnknownAPI(t *testing.T) {
	t.Parallel()
	if _, err := New(Config{APIKey: "x", API: "assistants"}); err == nil {
		t.Fatal("expected an error for an unknown API")
	}
	p, err := New(Config{APIKey: "x"})
	if err != nil || p.api != APIChatCompletions {
		t.Fatalf("default API = %q, %v", p.api, err)
	}
}

func TestBuildResponsesRequest(t *testing.T) {
	t.Parallel()
	maxTokens := 256
	temp := 0.3
	signed := schema.ThinkingPart("I should call the tool.")
	signed.Signature = "enc-1"
	req := provider.Request{
		Model:       "gpt-6-luna",
		MaxTokens:   &maxTokens,
		Temperature: &temp,
		Messages: []schema.Message{
			schema.SystemMessage("Be brief."),
			schema.UserMessage("Weather in Lima?"),
			{
				Role:      schema.RoleAssistant,
				Content:   []schema.ContentPart{signed, schema.ThinkingPart("unsigned, dropped"), schema.TextPart("Checking.")},
				ToolCalls: []schema.ToolCall{{ID: "call_1", Name: "weather", Arguments: json.RawMessage(`{"city":"Lima"}`)}},
			},
			schema.ToolResultMessage("call_1", "22C"),
		},
		Tools:      []schema.ToolDef{{Name: "weather", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice: provider.ToolChoiceRequired,
		Reasoning:  &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortHigh},
		Metadata:   map[string]string{"user_id": "u1"},
	}
	w, err := buildResponsesRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(w)
	var got map[string]any
	_ = json.Unmarshal(raw, &got)

	if got["store"] != false {
		t.Errorf("store = %v, want false", got["store"])
	}
	if got["max_output_tokens"] != float64(256) {
		t.Errorf("max_output_tokens = %v", got["max_output_tokens"])
	}
	if _, ok := got["temperature"]; ok {
		t.Error("temperature must be dropped when reasoning is on")
	}
	if r := got["reasoning"].(map[string]any); r["effort"] != "high" || r["summary"] != "auto" {
		t.Errorf("reasoning = %v", r)
	}
	if inc := got["include"].([]any); len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Errorf("include = %v", inc)
	}
	if got["tool_choice"] != "required" || got["user"] != "u1" {
		t.Errorf("tool_choice = %v, user = %v", got["tool_choice"], got["user"])
	}
	tool := got["tools"].([]any)[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "weather" {
		t.Errorf("tool = %v", tool)
	}

	input := got["input"].([]any)
	kinds := make([]string, 0, len(input))
	for _, it := range input {
		m := it.(map[string]any)
		k, _ := m["type"].(string)
		if k == "" {
			k = m["role"].(string)
		}
		kinds = append(kinds, k)
	}
	want := "system user reasoning assistant function_call function_call_output"
	if strings.Join(kinds, " ") != want {
		t.Errorf("input = %v, want %s", kinds, want)
	}
	reasoning := got["input"].([]any)[2].(map[string]any)
	if reasoning["encrypted_content"] != "enc-1" {
		t.Errorf("reasoning item = %v", reasoning)
	}
	if _, ok := reasoning["id"]; ok {
		t.Error("reasoning items are replayed without an id")
	}
	call := got["input"].([]any)[4].(map[string]any)
	if call["call_id"] != "call_1" || call["arguments"] != `{"city":"Lima"}` {
		t.Errorf("function_call = %v", call)
	}
	out := got["input"].([]any)[5].(map[string]any)
	if out["call_id"] != "call_1" || out["output"] != "22C" {
		t.Errorf("function_call_output = %v", out)
	}
}

func TestBuildResponsesRequest_StructuredAndImage(t *testing.T) {
	t.Parallel()
	req := provider.Request{
		Model: "m",
		Messages: []schema.Message{{
			Role:    schema.RoleUser,
			Content: []schema.ContentPart{schema.TextPart("What is it?"), schema.ImagePartURL("https://x/y.png")},
		}},
		ResponseFormat: &provider.ResponseFormat{Type: provider.ResponseFormatJSONSchema, Schema: []byte(`{"type":"object"}`)},
	}
	w, err := buildResponsesRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	if f := w.Text.Format; f.Type != "json_schema" || f.Name != "response" || !f.Strict {
		t.Errorf("format = %+v", f)
	}
	var parts []respContent
	if err := json.Unmarshal(w.Input[0].Content, &parts); err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0].Type != "input_text" || parts[1].Type != "input_image" || parts[1].ImageURL != "https://x/y.png" {
		t.Errorf("parts = %+v", parts)
	}
}

func TestBuildResponsesRequest_EncryptedReasoningOnlyForReasoningModels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"gpt-6-luna", true},
		{"gpt-5.4-nano", true},
		{"o4-mini", true},
		{"some-future-model", true},
		{"gpt-4.1-mini", false},
		{"gpt-4o", false},
		{"GPT-4-turbo", false},
		{"gpt-3.5-turbo", false},
		{"chatgpt-4o-latest", false},
		{"openai/gpt-4.1-mini", false},
		{"openai/gpt-6-luna", true},
	} {
		req, err := buildResponsesRequest(provider.Request{Model: tc.model, Messages: []schema.Message{schema.UserMessage("hi")}}, false)
		if err != nil {
			t.Fatalf("%s: %v", tc.model, err)
		}
		got := slices.Contains(req.Include, "reasoning.encrypted_content")
		if got != tc.want {
			t.Errorf("%s: include encrypted reasoning = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestBuildResponsesRequest_RejectsStopSequences(t *testing.T) {
	t.Parallel()
	_, err := buildResponsesRequest(provider.Request{Model: "m", StopSequences: []string{"x"}}, false)
	if !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
}

func TestResponses_Generate(t *testing.T) {
	t.Parallel()
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, `{
			"id":"resp_1","model":"gpt-6-luna","status":"completed",
			"output":[
				{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Need the tool."}],"encrypted_content":"enc-1"},
				{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"enc-2"},
				{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Lima\"}"}
			],
			"usage":{"input_tokens":50,"output_tokens":20,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":5}}
		}`)
	}))
	defer srv.Close()

	resp, err := newResponsesProvider(t, srv).Generate(context.Background(), provider.Request{
		Model:    "gpt-6-luna",
		Messages: []schema.Message{schema.UserMessage("hi")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/responses" {
		t.Errorf("path = %q", path)
	}
	if resp.StopReason != schema.StopReasonToolUse {
		t.Errorf("StopReason = %q", resp.StopReason)
	}
	c := resp.Message.Content
	if len(c) != 2 || c[0].Text != "Need the tool." || c[0].Signature != "enc-1" || c[1].Text != "" || c[1].Signature != "enc-2" {
		t.Errorf("thinking = %+v", c)
	}
	if len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].ID != "call_1" {
		t.Errorf("tool calls = %+v", resp.Message.ToolCalls)
	}
	u := resp.Usage
	if u.InputTokens != 50 || u.OutputTokens != 20 || u.CacheReadTokens != 10 || u.CacheCreationTokens != 5 {
		t.Errorf("usage = %+v", u)
	}
}

func TestResponses_GenerateStopReasons(t *testing.T) {
	t.Parallel()
	cases := []struct {
		body string
		want schema.StopReason
		text string
	}{
		{`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Hi"}]}]}`, schema.StopReasonEndTurn, "Hi"},
		{`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"Once"}]}]}`, schema.StopReasonMaxTokens, "Once"},
		{`{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"No."}]}]}`, schema.StopReasonRefusal, "No."},
	}
	for _, tc := range cases {
		r := &respResponse{}
		if err := json.Unmarshal([]byte(tc.body), r); err != nil {
			t.Fatal(err)
		}
		resp := responseFromResponses(r)
		if resp.StopReason != tc.want || resp.Message.Text() != tc.text {
			t.Errorf("%s: stop = %q text = %q", tc.body, resp.StopReason, resp.Message.Text())
		}
	}
}

func TestResponses_GenerateFailedStatus(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":"failed","error":{"code":"rate_limit_exceeded","message":"slow down"},"output":[]}`)
	}))
	defer srv.Close()
	_, err := newResponsesProvider(t, srv).Generate(context.Background(), provider.Request{
		Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
	})
	if !errors.Is(err, provider.ErrRateLimited) || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("err = %v", err)
	}
}

func TestResponses_Generate401(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"bad key"}}`)
	}))
	defer srv.Close()
	_, err := newResponsesProvider(t, srv).Generate(context.Background(), provider.Request{
		Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
	})
	if !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
}

// sseEvents renders events the way the Responses API streams them.
func sseEvents(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(e), &head)
		b.WriteString("event: " + head.Type + "\ndata: " + e + "\n\n")
	}
	return b.String()
}

func TestResponses_Stream(t *testing.T) {
	t.Parallel()
	body := sseEvents(
		`{"type":"response.created","response":{"model":"gpt-6-luna","status":"in_progress","output":[]}}`,
		`{"type":"response.in_progress","response":{"model":"gpt-6-luna","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"Thinking"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Thinking"}],"encrypted_content":"enc-1"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"Let me "}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"check."}`,
		`{"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","call_id":"call_1","name":"weather","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"{\"city\":"}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"\"Lima\"}"}`,
		`{"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Lima\"}"}}`,
		`{"type":"response.output_item.added","output_index":3,"item":{"type":"function_call","call_id":"call_2","name":"time","arguments":""}}`,
		`{"type":"response.output_item.done","output_index":3,"item":{"type":"function_call","call_id":"call_2","name":"time","arguments":"{}"}}`,
		`{"type":"response.completed","response":{"model":"gpt-6-luna","status":"completed","output":[],"usage":{"input_tokens":40,"output_tokens":12}}}`,
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	r, err := newResponsesProvider(t, srv).Stream(context.Background(), provider.Request{
		Model: "gpt-6-luna", Messages: []schema.Message{schema.UserMessage("hi")},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := provider.CollectStream(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Model != "gpt-6-luna" || resp.StopReason != schema.StopReasonToolUse {
		t.Errorf("model = %q stop = %q", resp.Model, resp.StopReason)
	}
	if resp.Message.Text() != "Let me check." {
		t.Errorf("text = %q", resp.Message.Text())
	}
	var thinking []schema.ContentPart
	for _, p := range resp.Message.Content {
		if p.Type == schema.ContentTypeThinking {
			thinking = append(thinking, p)
		}
	}
	if len(thinking) != 1 || thinking[0].Text != "Thinking" || thinking[0].Signature != "enc-1" {
		t.Errorf("thinking = %+v", thinking)
	}
	tc := resp.Message.ToolCalls
	if len(tc) != 2 || tc[0].ID != "call_1" || string(tc[0].Arguments) != `{"city":"Lima"}` ||
		tc[1].ID != "call_2" || string(tc[1].Arguments) != `{}` {
		t.Errorf("tool calls = %+v", tc)
	}
	if resp.Usage.InputTokens != 40 || resp.Usage.OutputTokens != 12 {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

func TestResponses_StreamErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want error
	}{
		"error event": {
			sseEvents(`{"type":"response.created","response":{"model":"m","output":[]}}`,
				`{"type":"error","code":"rate_limit_exceeded","message":"slow down"}`),
			provider.ErrRateLimited,
		},
		"failed response": {
			sseEvents(`{"type":"response.failed","response":{"status":"failed","output":[],"error":{"code":"server_error","message":"boom"}}}`),
			provider.ErrServer,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			r, err := newResponsesProvider(t, srv).Stream(context.Background(), provider.Request{
				Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := provider.CollectStream(context.Background(), r); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestResponses_StreamTruncated(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sseEvents(
			`{"type":"response.created","response":{"model":"m","output":[]}}`,
			`{"type":"response.output_text.delta","output_index":0,"delta":"Hal"}`,
		))
	}))
	defer srv.Close()
	r, err := newResponsesProvider(t, srv).Stream(context.Background(), provider.Request{
		Model: "m", Messages: []schema.Message{schema.UserMessage("hi")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.CollectStream(context.Background(), r); err == nil || !strings.Contains(err.Error(), "before the response completed") {
		t.Fatalf("err = %v, want a truncation error", err)
	}
}

// TestInputContent_BlankTextBesideImageIsOmitted checks that a text part
// with no text is not sent as {"type":"input_text"}, while text with
// content keeps its place beside the image.
func TestInputContent_BlankTextBesideImageIsOmitted(t *testing.T) {
	t.Parallel()
	img := schema.ImagePartURL("https://x/y.png")
	imgJSON := `{"type":"input_image","image_url":"https://x/y.png"}`
	cases := []struct {
		name  string
		parts []schema.ContentPart
		want  string
	}{
		{"empty text before the image", []schema.ContentPart{schema.TextPart(""), img}, "[" + imgJSON + "]"},
		{"white space beside the image", []schema.ContentPart{schema.TextPart(" \n\t"), img, schema.TextPart(" ")}, "[" + imgJSON + "]"},
		{"text kept verbatim and in order", []schema.ContentPart{schema.TextPart(" look "), img, schema.TextPart("and this")},
			`[{"type":"input_text","text":" look "},` + imgJSON + `,{"type":"input_text","text":"and this"}]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			items, err := messageToItems(schema.Message{Role: schema.RoleUser, Content: c.parts})
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 || string(items[0].Content) != c.want {
				t.Fatalf("items = %+v, want one user item with content %s", items, c.want)
			}
		})
	}
}
