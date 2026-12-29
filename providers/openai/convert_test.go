package openai

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestRoleToWire_Mapping(t *testing.T) {
	t.Parallel()
	cases := map[schema.Role]string{
		schema.RoleSystem:    "system",
		schema.RoleUser:      "user",
		schema.RoleAssistant: "assistant",
		schema.RoleTool:      "tool",
	}
	for in, want := range cases {
		got, err := roleToWire(in)
		if err != nil || got != want {
			t.Errorf("roleToWire(%q) = %q,%v; want %q,nil", in, got, err, want)
		}
	}
	if _, err := roleToWire(schema.Role("alien")); !errors.Is(err, provider.ErrInvalidRequest) {
		t.Errorf("unknown role should map to ErrInvalidRequest, got %v", err)
	}
}

func TestNormalizeFinishReason(t *testing.T) {
	t.Parallel()
	cases := map[string]schema.StopReason{
		"stop":           schema.StopReasonEndTurn,
		"length":         schema.StopReasonMaxTokens,
		"tool_calls":     schema.StopReasonToolUse,
		"function_call":  schema.StopReasonToolUse,
		"content_filter": schema.StopReasonRefusal,
		"":               "",
		"weird_value":    schema.StopReason("weird_value"),
	}
	for in, want := range cases {
		if got := normalizeFinishReason(in); got != want {
			t.Errorf("normalizeFinishReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMessageToWire_TextOnlyUsesStringContent(t *testing.T) {
	t.Parallel()
	wm, err := messageToWire(schema.UserMessage("hello"))
	if err != nil {
		t.Fatal(err)
	}
	var s string
	if err := json.Unmarshal(wm.Content, &s); err != nil {
		t.Fatalf("content should be a JSON string: %s", wm.Content)
	}
	if s != "hello" {
		t.Errorf("decoded content = %q", s)
	}
}

func TestMessageToWire_MultimodalUsesArrayContent(t *testing.T) {
	t.Parallel()
	m := schema.Message{
		Role: schema.RoleUser,
		Content: []schema.ContentPart{
			schema.TextPart("look"),
			schema.ImagePartURL("https://example.com/x.png"),
		},
	}
	wm, err := messageToWire(m)
	if err != nil {
		t.Fatal(err)
	}
	var parts []wireContentPart
	if err := json.Unmarshal(wm.Content, &parts); err != nil {
		t.Fatalf("expected array content, got: %s", wm.Content)
	}
	if len(parts) != 2 {
		t.Fatalf("parts = %d", len(parts))
	}
	if parts[0].Type != "text" || parts[0].Text != "look" {
		t.Errorf("first = %+v", parts[0])
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil || parts[1].ImageURL.URL != "https://example.com/x.png" {
		t.Errorf("second = %+v", parts[1])
	}
}

func TestMessageToWire_AssistantToolCallsOnly(t *testing.T) {
	t.Parallel()
	m := schema.Message{
		Role: schema.RoleAssistant,
		ToolCalls: []schema.ToolCall{
			{ID: "call_1", Name: "weather", Arguments: json.RawMessage(`{"city":"Quito"}`)},
		},
	}
	wm, err := messageToWire(m)
	if err != nil {
		t.Fatal(err)
	}
	if wm.Content != nil {
		t.Errorf("Content should be nil for tool-call-only messages, got %s", wm.Content)
	}
	if len(wm.ToolCalls) != 1 || wm.ToolCalls[0].ID != "call_1" {
		t.Errorf("ToolCalls = %+v", wm.ToolCalls)
	}
	if wm.ToolCalls[0].Function.Arguments != `{"city":"Quito"}` {
		t.Errorf("Arguments encoding wrong: %q", wm.ToolCalls[0].Function.Arguments)
	}
}

func TestImageToURL_InlineBase64(t *testing.T) {
	t.Parallel()
	got, err := imageToURL(&schema.ImageContent{Data: []byte{0x89, 0x50}, Media: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "data:image/png;base64,") {
		t.Errorf("expected data URL, got %q", got)
	}
}

func TestImageToURL_MissingMedia(t *testing.T) {
	t.Parallel()
	_, err := imageToURL(&schema.ImageContent{Data: []byte{0x89}})
	if !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
}

func TestImageToURL_Empty(t *testing.T) {
	t.Parallel()
	_, err := imageToURL(&schema.ImageContent{})
	if !errors.Is(err, provider.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
}

func TestToolChoiceToWire(t *testing.T) {
	t.Parallel()
	cases := map[provider.ToolChoice]string{
		provider.ToolChoiceAuto:     `"auto"`,
		provider.ToolChoiceNone:     `"none"`,
		provider.ToolChoiceRequired: `"required"`,
	}
	for in, want := range cases {
		got := toolChoiceToWire(in)
		if string(got) != want {
			t.Errorf("toolChoiceToWire(%q) = %s, want %s", in, got, want)
		}
	}
	if toolChoiceToWire(provider.ToolChoice("")) != nil {
		t.Error("empty ToolChoice should map to nil")
	}
}

func TestResponseFormatToWire(t *testing.T) {
	t.Parallel()
	if responseFormatToWire(nil) != nil {
		t.Error("nil ResponseFormat should map to nil")
	}
	w := responseFormatToWire(&provider.ResponseFormat{Type: provider.ResponseFormatJSONObject})
	if w == nil || w.Type != "json_object" {
		t.Errorf("json_object mapping wrong: %+v", w)
	}
	w = responseFormatToWire(&provider.ResponseFormat{
		Type:   provider.ResponseFormatJSONSchema,
		Schema: json.RawMessage(`{"type":"object"}`),
		Name:   "myschema",
	})
	if w == nil || w.Type != "json_schema" || w.JSONSchema == nil || w.JSONSchema.Name != "myschema" || !w.JSONSchema.Strict {
		t.Errorf("json_schema mapping wrong: %+v", w)
	}
}

func TestBuildRequest_ParametersForwarded(t *testing.T) {
	t.Parallel()
	mt := 256
	temp := 0.7
	topP := 0.9
	w, err := buildRequest(provider.Request{
		Model:         "x",
		Messages:      []schema.Message{schema.UserMessage("hi")},
		MaxTokens:     &mt,
		Temperature:   &temp,
		TopP:          &topP,
		StopSequences: []string{"END"},
		Metadata:      map[string]string{"user_id": "alice"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if w.MaxTokens == nil || *w.MaxTokens != mt {
		t.Errorf("MaxTokens = %v", w.MaxTokens)
	}
	if !w.Stream {
		t.Error("Stream must be true")
	}
	if w.StreamOptions == nil || !w.StreamOptions.IncludeUsage {
		t.Errorf("StreamOptions = %+v", w.StreamOptions)
	}
	if w.User != "alice" {
		t.Errorf("User = %q", w.User)
	}
	if w.Stop[0] != "END" {
		t.Errorf("Stop = %+v", w.Stop)
	}
}

func TestBuildRequest_ToolsAttached(t *testing.T) {
	t.Parallel()
	w, err := buildRequest(provider.Request{
		Model:    "x",
		Messages: []schema.Message{schema.UserMessage("hi")},
		Tools: []schema.ToolDef{{
			Name:        "weather",
			Description: "get weather",
			Schema:      []byte(`{"type":"object"}`),
		}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Tools) != 1 || w.Tools[0].Function.Name != "weather" || w.Tools[0].Type != "function" {
		t.Errorf("tools = %+v", w.Tools)
	}
}

func TestKindForStatus(t *testing.T) {
	t.Parallel()
	cases := map[int]error{
		401: provider.ErrAuth,
		403: provider.ErrAuth,
		429: provider.ErrRateLimited,
		400: provider.ErrInvalidRequest,
		404: provider.ErrInvalidRequest,
		500: provider.ErrServer,
		503: provider.ErrServer,
		200: nil,
	}
	for code, want := range cases {
		if got := kindForStatus(code); !sentinelEqual(got, want) {
			t.Errorf("kindForStatus(%d) = %v, want %v", code, got, want)
		}
	}
}

// sentinelEqual compares classifier helpers' return values (a known
// sentinel from pkg/provider or nil). errorlint flags == on errors, but
// these are not wrapped — so we explicitly opt into errors.Is with a
// nil-safe shim.
func sentinelEqual(got, want error) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return errors.Is(got, want)
}

func TestKindForType(t *testing.T) {
	t.Parallel()
	cases := []struct {
		t, c string
		want error
	}{
		{"invalid_request_error", "", provider.ErrInvalidRequest},
		{"invalid_request_error", "context_length_exceeded", provider.ErrContextWindow},
		{"authentication_error", "", provider.ErrAuth},
		{"permission_error", "", provider.ErrAuth},
		{"rate_limit_error", "", provider.ErrRateLimited},
		{"server_error", "", provider.ErrServer},
		{"", "context_length_exceeded", provider.ErrContextWindow},
		{"", "rate_limit_exceeded", provider.ErrRateLimited},
		{"", "invalid_api_key", provider.ErrAuth},
		{"invalid_request_error", "invalid_api_key", provider.ErrAuth},
		{"unknown", "unknown", nil},
	}
	for _, c := range cases {
		if got := kindForType(c.t, c.c); !sentinelEqual(got, c.want) {
			t.Errorf("kindForType(%q,%q) = %v, want %v", c.t, c.c, got, c.want)
		}
	}
}

func TestDecodeContent_StringForm(t *testing.T) {
	t.Parallel()
	s, err := decodeContent(json.RawMessage(`"hello"`))
	if err != nil || s != "hello" {
		t.Errorf("decodeContent string form failed: %q, %v", s, err)
	}
}

func TestDecodeContent_ArrayForm(t *testing.T) {
	t.Parallel()
	s, err := decodeContent(json.RawMessage(`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`))
	if err != nil || s != "ab" {
		t.Errorf("decodeContent array form failed: %q, %v", s, err)
	}
}

func TestDecodeContent_Empty(t *testing.T) {
	t.Parallel()
	s, err := decodeContent(nil)
	if err != nil || s != "" {
		t.Errorf("decodeContent(nil) = %q, %v", s, err)
	}
}

// TestPartsToWire_SkipsThinking guarantees a captured reasoning part on
// an assistant turn can be fed back into a request without error: it is
// skipped, not rejected.
func TestPartsToWire_SkipsThinking(t *testing.T) {
	t.Parallel()
	out, err := partsToWire([]schema.ContentPart{
		schema.ThinkingPart("internal reasoning"),
		schema.TextPart("answer"),
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(out) != 1 || out[0].Text != "answer" {
		t.Fatalf("got %+v, want single text part %q", out, "answer")
	}
}

// TestBuildRequest_Reasoning verifies Request.Reasoning maps to OpenAI's
// reasoning_effort (defaulting to medium), and off = no field.
func TestBuildRequest_Reasoning(t *testing.T) {
	t.Parallel()

	off, err := buildRequest(provider.Request{Model: "m"}, false)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if off.ReasoningEffort != "" {
		t.Errorf("ReasoningEffort = %q, want empty", off.ReasoningEffort)
	}

	def, _ := buildRequest(provider.Request{
		Model:     "m",
		Reasoning: &provider.ReasoningConfig{Enabled: true},
	}, false)
	if def.ReasoningEffort != "medium" {
		t.Errorf("ReasoningEffort = %q, want medium (default)", def.ReasoningEffort)
	}

	hi, _ := buildRequest(provider.Request{
		Model:     "m",
		Reasoning: &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortHigh},
	}, false)
	if hi.ReasoningEffort != "high" {
		t.Errorf("ReasoningEffort = %q, want high", hi.ReasoningEffort)
	}
}

// TestResponseFromWire_SurfacesReasoningContent verifies reasoning_content
// becomes a thinking part while the answer text stays clean.
func TestResponseFromWire_SurfacesReasoningContent(t *testing.T) {
	t.Parallel()
	r := &chatResponse{
		Model: "deepseek-reasoner",
		Choices: []wireChoice{{
			Message: wireMessage{
				Role:             "assistant",
				Content:          json.RawMessage(`"the final answer"`),
				ReasoningContent: "chain of thought",
			},
			FinishReason: "stop",
		}},
	}
	resp, err := responseFromWire(providerName, r, nil)
	if err != nil {
		t.Fatalf("responseFromWire: %v", err)
	}
	if got := resp.Message.Text(); got != "the final answer" {
		t.Errorf("Text() = %q, want %q", got, "the final answer")
	}
	var thinks []string
	for _, p := range resp.Message.Content {
		if p.Type == schema.ContentTypeThinking {
			thinks = append(thinks, p.Text)
		}
	}
	if len(thinks) != 1 || thinks[0] != "chain of thought" {
		t.Errorf("thinking = %v, want [chain of thought]", thinks)
	}
}

// Regression for audit M8: o-series reasoning models reject max_tokens
// (require max_completion_tokens) and temperature/top_p. Those params
// must be moved/dropped when Reasoning is enabled.
func TestBuildRequest_ReasoningMovesParamsForOSeries(t *testing.T) {
	mt, temp, top := 100, 0.7, 0.9
	out, err := buildRequest(provider.Request{
		Model:       "o3",
		Messages:    []schema.Message{schema.UserMessage("hi")},
		MaxTokens:   &mt,
		Temperature: &temp,
		TopP:        &top,
		Reasoning:   &provider.ReasoningConfig{Enabled: true},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if out.MaxTokens != nil {
		t.Errorf("max_tokens must be dropped for reasoning models (regression of M8), got %d", *out.MaxTokens)
	}
	if out.MaxCompletionTokens == nil || *out.MaxCompletionTokens != 100 {
		t.Errorf("max_tokens must move to max_completion_tokens (M8), got %v", out.MaxCompletionTokens)
	}
	if out.Temperature != nil || out.TopP != nil {
		t.Errorf("temperature/top_p must be dropped for reasoning models (M8)")
	}
}

// OpenAI retired max_tokens and its newer models reject it; the gateways
// that speak this API mostly know only max_tokens. The field follows the
// endpoint.
func TestTokenCapFollowsTheEndpoint(t *testing.T) {
	t.Parallel()
	limit := 300
	req := provider.Request{Model: "gpt-5", MaxTokens: &limit,
		Messages: []schema.Message{schema.UserMessage("hola")}}

	toOpenAI, err := buildRequestFor(req, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if toOpenAI.MaxTokens != nil || toOpenAI.MaxCompletionTokens == nil || *toOpenAI.MaxCompletionTokens != 300 {
		t.Errorf("to OpenAI: max_tokens=%v max_completion_tokens=%v", toOpenAI.MaxTokens, toOpenAI.MaxCompletionTokens)
	}
	toGateway, err := buildRequestFor(req, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if toGateway.MaxCompletionTokens != nil || toGateway.MaxTokens == nil || *toGateway.MaxTokens != 300 {
		t.Errorf("to a gateway: max_tokens=%v max_completion_tokens=%v", toGateway.MaxTokens, toGateway.MaxCompletionTokens)
	}

	own, _ := New(Config{APIKey: "k"})
	if !own.completionTokens() {
		t.Error("the default endpoint is OpenAI and wants max_completion_tokens")
	}
	gateway, _ := New(Config{APIKey: "k", BaseURL: "https://api.deepseek.com/v1"})
	if gateway.completionTokens() {
		t.Error("a gateway is sent max_tokens")
	}
}

// TestMessageToWire_BlankTextBesideImageIsOmitted checks that a text part
// with no text is not sent as {"type":"text"}, which the API rejects,
// while text with content keeps its place beside the image.
func TestMessageToWire_BlankTextBesideImageIsOmitted(t *testing.T) {
	t.Parallel()
	img := schema.ImagePartURL("https://example.com/x.png")
	imgJSON := `{"type":"image_url","image_url":{"url":"https://example.com/x.png"}}`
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
			wm, err := messageToWire(schema.Message{Role: schema.RoleUser, Content: c.parts})
			if err != nil {
				t.Fatal(err)
			}
			if string(wm.Content) != c.want {
				t.Fatalf("content = %s, want %s", wm.Content, c.want)
			}
		})
	}
}

// TestMessageToWire_AssistantWithNoTextLeftSendsEmptyString checks that
// an assistant turn with no text left and no tool calls is sent as an
// empty text message is, "content":"", not as an empty list.
func TestMessageToWire_AssistantWithNoTextLeftSendsEmptyString(t *testing.T) {
	t.Parallel()
	for name, parts := range map[string][]schema.ContentPart{
		"reasoning and blank text": {schema.ThinkingPart("plan"), schema.TextPart(" ")},
		"reasoning only":           {schema.ThinkingPart("plan")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wm, err := messageToWire(schema.Message{Role: schema.RoleAssistant, Content: parts})
			if err != nil {
				t.Fatal(err)
			}
			if string(wm.Content) != `""` {
				t.Fatalf("content = %s, want \"\"", wm.Content)
			}
		})
	}
	// Same as an assistant message whose only part is empty text.
	wm, err := messageToWire(schema.AssistantMessage(""))
	if err != nil || string(wm.Content) != `""` {
		t.Fatalf("empty text message: content = %s, err = %v, want \"\"", wm.Content, err)
	}
}

// TestMessageToWire_AssistantReasoningAndBlankTextWithToolCalls checks
// that a turn holding only reasoning, blank text and tool calls is sent
// as a tool-call-only turn, with no content.
func TestMessageToWire_AssistantReasoningAndBlankTextWithToolCalls(t *testing.T) {
	t.Parallel()
	wm, err := messageToWire(schema.Message{
		Role:      schema.RoleAssistant,
		Content:   []schema.ContentPart{schema.ThinkingPart("plan"), schema.TextPart("")},
		ToolCalls: []schema.ToolCall{{ID: "call_1", Name: "weather", Arguments: json.RawMessage(`{}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if wm.Content != nil {
		t.Errorf("Content = %s, want none", wm.Content)
	}
	if len(wm.ToolCalls) != 1 || wm.ToolCalls[0].ID != "call_1" {
		t.Errorf("ToolCalls = %+v", wm.ToolCalls)
	}
}
