//go:build integration

package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// These tests hit the real DeepSeek API and consume tokens. They run only
// under the "integration" build tag AND when DEEPSEEK_API_KEY is set.
//
//	export DEEPSEEK_API_KEY=sk-...
//	go test -tags=integration ./...

func newIntegrationProvider(t *testing.T) *Provider {
	t.Helper()
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Skip("DEEPSEEK_API_KEY not set; skipping integration test")
	}
	p, err := New(Config{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ctxFor(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func maxTokens(n int) *int { return &n }

func TestIntegration_Generate(t *testing.T) {
	p := newIntegrationProvider(t)
	for _, model := range []string{"deepseek-flash", "deepseek-v4-pro"} {
		t.Run(model, func(t *testing.T) {
			resp, err := p.Generate(ctxFor(t), provider.Request{
				Model:     model,
				MaxTokens: maxTokens(32),
				Messages:  []schema.Message{schema.UserMessage("Reply with the single word: pong")},
			})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Message.Text() == "" || resp.Usage.ReasoningTokens != 0 {
				t.Errorf("text %q, reasoning tokens %d (thinking should be off)", resp.Message.Text(), resp.Usage.ReasoningTokens)
			}
		})
	}
}

func TestIntegration_StreamWithReasoning(t *testing.T) {
	p := newIntegrationProvider(t)
	s, err := p.Stream(ctxFor(t), provider.Request{
		Model:     "deepseek-flash",
		MaxTokens: maxTokens(2048),
		Reasoning: &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortLow},
		Messages:  []schema.Message{schema.UserMessage("What is 17 * 23? Answer with the number only.")},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := provider.CollectStream(ctxFor(t), s)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Text() == "" || len(resp.Message.Content) < 2 || resp.Message.Content[0].Type != schema.ContentTypeThinking {
		t.Errorf("want thinking then text, got %+v", resp.Message.Content)
	}
}

// TestIntegration_WebSearchTwoTurns checks the steps of a search go back
// on the next turn: DeepSeek accepts them, and the model answers from
// what it found.
func TestIntegration_WebSearchTwoTurns(t *testing.T) {
	p := newIntegrationProvider(t)
	tools := []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	msgs := []schema.Message{schema.UserMessage("Search the web: what is the latest stable Go release? One sentence.")}
	for turn := 0; turn < 2; turn++ {
		resp, err := p.Generate(ctxFor(t), provider.Request{
			Model: "deepseek-flash", MaxTokens: maxTokens(1024), Messages: msgs, ProviderTools: tools,
		})
		if err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if resp.Message.Text() == "" {
			t.Fatalf("turn %d: empty answer", turn)
		}
		if turn == 0 {
			if !resp.Message.Content[0].IsProviderTool() || resp.Usage.WebSearches == 0 {
				t.Fatalf("no search ran: %+v usage %+v", resp.Message.Content, resp.Usage)
			}
		}
		msgs = append(msgs, resp.Message, schema.UserMessage("And the release before it? One sentence."))
	}
}

// TestIntegration_FunctionsWithWebSearch checks a request that declares
// both is accepted, and that the function call and its thinking go back
// accepted on the next request.
func TestIntegration_FunctionsWithWebSearch(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		t.Run(map[bool]string{false: "generate", true: "stream"}[streamed], func(t *testing.T) {
			p := newIntegrationProvider(t)
			req := provider.Request{
				Model:     "deepseek-flash",
				MaxTokens: maxTokens(2048),
				Tools: []schema.ToolDef{{
					Name: "local_time", Description: "Current local time in a city.",
					Schema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
				}},
				ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}},
				Messages: []schema.Message{schema.UserMessage(
					"Two things: call local_time for Lima, and search the web for the most recent stable Go release.")},
			}
			ask := func() *provider.Response {
				if !streamed {
					resp, err := p.Generate(ctxFor(t), req)
					if err != nil {
						t.Fatal(err)
					}
					return resp
				}
				s, err := p.Stream(ctxFor(t), req)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := provider.CollectStream(ctxFor(t), s)
				if err != nil {
					t.Fatal(err)
				}
				return resp
			}

			// The turn runs the search and returns the function call, or
			// answers after both.
			searched := false
			for range 3 {
				resp := ask()
				for _, part := range resp.Message.Content {
					if part.IsProviderTool() && part.ProviderTool.Kind == schema.ProviderToolWebSearch {
						searched = true
					}
				}
				req.Messages = append(req.Messages, resp.Message)
				if len(resp.Message.ToolCalls) == 0 {
					break
				}
				for _, c := range resp.Message.ToolCalls {
					req.Messages = append(req.Messages, schema.ToolResultMessage(c.ID, `{"time":"14:05"}`))
				}
			}
			if !searched {
				t.Errorf("no web search ran; reply: %q", req.Messages[len(req.Messages)-1].Text())
			}
		})
	}
}

func TestIntegration_BadKey(t *testing.T) {
	newIntegrationProvider(t)
	p, _ := New(Config{APIKey: "sk-invalid"})
	_, err := p.Generate(ctxFor(t), provider.Request{Model: "deepseek-flash", Messages: []schema.Message{schema.UserMessage("hi")}})
	if !errors.Is(err, provider.ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}
