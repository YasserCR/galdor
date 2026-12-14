//go:build integration

package openai

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// These tests hit OpenAI's Responses API. They run under the "integration"
// build tag when OPENAI_API_KEY is set, and always against api.openai.com.

// responsesModels are a small reasoning model and a GPT-6 model, which
// rejects function tools with reasoning on Chat Completions.
var responsesModels = []string{"gpt-5.4-nano", "gpt-6-luna"}

func newResponsesIntegrationProvider(t *testing.T) *Provider {
	t.Helper()
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		t.Skip("OPENAI_API_KEY not set; skipping integration test")
	}
	p, err := New(Config{APIKey: key, API: APIResponses})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var weatherTool = schema.ToolDef{
	Name:        "get_weather",
	Description: "Current weather for a city.",
	Schema:      json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
}

// TestIntegration_Responses_ReasoningToolRoundTrip runs a tool call with
// reasoning on, then sends the result back with the encrypted reasoning,
// both without and with streaming.
func TestIntegration_Responses_ReasoningToolRoundTrip(t *testing.T) {
	p := newResponsesIntegrationProvider(t)
	for _, model := range responsesModels {
		for _, stream := range []bool{false, true} {
			name := model + "/generate"
			if stream {
				name = model + "/stream"
			}
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
				defer cancel()
				maxTokens := 4096
				req := provider.Request{
					Model:     model,
					MaxTokens: &maxTokens,
					Reasoning: &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortMedium},
					Tools:     []schema.ToolDef{weatherTool},
					Messages: []schema.Message{schema.UserMessage(
						"Which South American capital starts with L and has 4 letters? Get its weather with the tool, then answer in one sentence.")},
				}
				call := func() *provider.Response {
					t.Helper()
					var resp *provider.Response
					var err error
					if stream {
						var r provider.StreamReader
						if r, err = p.Stream(ctx, req); err == nil {
							resp, err = provider.CollectStream(ctx, r)
						}
					} else {
						resp, err = p.Generate(ctx, req)
					}
					if err != nil {
						t.Fatalf("call: %v", err)
					}
					return resp
				}

				first := call()
				if first.StopReason != schema.StopReasonToolUse || len(first.Message.ToolCalls) == 0 {
					t.Fatalf("first turn: stop=%q calls=%d", first.StopReason, len(first.Message.ToolCalls))
				}
				signed := 0
				for _, part := range first.Message.Content {
					if part.Type == schema.ContentTypeThinking && part.Signature != "" {
						signed++
					}
				}
				t.Logf("first turn: %d encrypted reasoning items, usage %+v", signed, first.Usage)

				req.Messages = append(req.Messages, first.Message)
				for _, tc := range first.Message.ToolCalls {
					req.Messages = append(req.Messages, schema.ToolResultMessage(tc.ID, "22C and sunny"))
				}
				second := call()
				if second.StopReason != schema.StopReasonEndTurn || second.Message.Text() == "" {
					t.Fatalf("second turn: stop=%q text=%q", second.StopReason, second.Message.Text())
				}
				t.Logf("answer: %s", second.Message.Text())
			})
		}
	}
}

// TestIntegration_Responses_StructuredOutput checks that a JSON schema
// response format comes back as matching JSON.
func TestIntegration_Responses_StructuredOutput(t *testing.T) {
	p := newResponsesIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	type city struct {
		Name    string `json:"name"`
		Country string `json:"country"`
	}
	resp, err := p.Generate(ctx, provider.Request{
		Model:    "gpt-5.4-nano",
		Messages: []schema.Message{schema.UserMessage("Name the capital of Peru.")},
		ResponseFormat: &provider.ResponseFormat{
			Type:   provider.ResponseFormatJSONSchema,
			Name:   "city",
			Schema: []byte(`{"type":"object","properties":{"name":{"type":"string"},"country":{"type":"string"}},"required":["name","country"],"additionalProperties":false}`),
		},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var c city
	if err := json.Unmarshal([]byte(resp.Message.Text()), &c); err != nil || c.Name == "" {
		t.Fatalf("reply %q: %v", resp.Message.Text(), err)
	}
}

// TestIntegration_Responses_MaxTokens checks that a capped reply reports
// StopReasonMaxTokens.
func TestIntegration_Responses_MaxTokens(t *testing.T) {
	p := newResponsesIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	maxTokens := 16
	resp, err := p.Generate(ctx, provider.Request{
		Model:     "gpt-4.1-mini",
		MaxTokens: &maxTokens,
		Messages:  []schema.Message{schema.UserMessage("Write a long poem about the sea.")},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.StopReason != schema.StopReasonMaxTokens {
		t.Errorf("StopReason = %q, want max_tokens", resp.StopReason)
	}
}
