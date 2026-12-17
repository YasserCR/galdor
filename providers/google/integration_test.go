//go:build integration

package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// These tests hit the real Gemini API (AI Studio) and consume tokens. They
// run only under the "integration" build tag AND when GOOGLE_API_KEY is
// set.
//
//	export GOOGLE_API_KEY=AIza...
//	go test -tags=integration ./providers/google/...
//
// Each test uses minimal prompts to keep cost negligible. The AI Studio
// free tier covers these comfortably.

// testModels are exercised in the basic generation test. Both are
// production aliases. Add others by setting GOOGLE_EXTRA_MODELS to a
// comma-separated list.
var testModels = []string{
	"gemini-3.8-flash",
	"gemini-3.5-flash-lite",
}

func newIntegrationProvider(t *testing.T) *Provider {
	t.Helper()
	key := os.Getenv("GOOGLE_API_KEY")
	if key == "" {
		t.Skip("GOOGLE_API_KEY not set; skipping integration test")
	}
	p, err := New(Config{APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// smallMaxTokens leaves room for the thinking that Gemini 3.x flash
// models do before answering: thought tokens count against the output
// cap, so a tight cap ends the turn with an empty reply.
func smallMaxTokens() *int {
	v := 512
	return &v
}

func TestIntegration_GenerateBasic_Models(t *testing.T) {
	p := newIntegrationProvider(t)
	for _, model := range testModels {
		model := model
		t.Run(model, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			resp, err := p.Generate(ctx, provider.Request{
				Model:     model,
				MaxTokens: smallMaxTokens(),
				Messages: []schema.Message{
					schema.SystemMessage("Reply with a single word."),
					schema.UserMessage("Say 'pong'."),
				},
			})
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			text := resp.Message.Text()
			if text == "" {
				t.Fatal("empty reply")
			}
			t.Logf("model=%s reply=%q stop=%s in=%d out=%d",
				model, text, resp.StopReason,
				resp.Usage.InputTokens, resp.Usage.OutputTokens)
			if resp.Usage.InputTokens == 0 {
				t.Errorf("Usage not reported: %+v", resp.Usage)
			}
		})
	}
}

func TestIntegration_Stream(t *testing.T) {
	p := newIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	stream, err := p.Stream(ctx, provider.Request{
		Model:     "gemini-3.8-flash",
		MaxTokens: smallMaxTokens(),
		Messages: []schema.Message{
			schema.UserMessage("Count 1 to 3, comma-separated, nothing else."),
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()

	var sawStart, sawStop bool
	var chunks int
	for {
		ev, err := stream.Recv(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Recv: %v", err)
		}
		switch ev.Type {
		case provider.EventMessageStart:
			sawStart = true
		case provider.EventContentDelta:
			chunks++
		case provider.EventMessageStop:
			sawStop = true
			t.Logf("stop reason=%s in=%d out=%d", ev.StopReason, ev.Usage.InputTokens, ev.Usage.OutputTokens)
		}
	}
	if !sawStart || !sawStop || chunks == 0 {
		t.Errorf("stream invariants: start=%v stop=%v chunks=%d", sawStart, sawStop, chunks)
	}
}

func TestIntegration_AuthFailure(t *testing.T) {
	if os.Getenv("GOOGLE_API_KEY") == "" {
		t.Skip("GOOGLE_API_KEY not set")
	}
	// AI Studio keys start with AIza; this one is syntactically plausible
	// but invalid.
	p, err := New(Config{APIKey: "AIzaInvalid0000000000000000000000000000"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = p.Generate(ctx, provider.Request{
		Model:     "gemini-3.8-flash",
		MaxTokens: smallMaxTokens(),
		Messages:  []schema.Message{schema.UserMessage("hi")},
	})
	if !errors.Is(err, provider.ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
}

// TestIntegration_ThinkingLevel checks that Reasoning.Effort reaches Gemini
// 3+ as thinkingLevel and that thought summaries come back.
func TestIntegration_ThinkingLevel(t *testing.T) {
	p := newIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	maxTokens := 2048
	resp, err := p.Generate(ctx, provider.Request{
		Model:     "gemini-3.5-flash-lite",
		MaxTokens: &maxTokens,
		Reasoning: &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortLow},
		Messages:  []schema.Message{schema.UserMessage("A bat and a ball cost $1.10 in total. The bat costs $1.00 more than the ball. Take the price of the ball in cents, multiply it by 37, then add the number of days in a leap-year February. Reply with the final number only.")},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	thought := false
	for _, part := range resp.Message.Content {
		if part.Type == schema.ContentTypeThinking && part.Text != "" {
			thought = true
		}
	}
	if !thought {
		t.Errorf("no thought summary in %+v", resp.Message.Content)
	}
	if resp.Message.Text() == "" {
		t.Errorf("empty answer (stop=%s)", resp.StopReason)
	}
}

type mulArgs struct {
	A int `json:"a"`
	B int `json:"b"`
}

// TestIntegration_ToolRoundTrip sends a struct-derived tool schema (with
// additionalProperties), lets the model call it, sends the result back
// with the model's thought signature, and checks the final answer.
func TestIntegration_ToolRoundTrip(t *testing.T) {
	p := newIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	tools := []schema.ToolDef{{
		Name:        "multiply",
		Description: "Multiply two integers",
		Schema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},` +
			`"required":["a","b"],"additionalProperties":false}`),
	}}
	msgs := []schema.Message{schema.UserMessage("Use the multiply tool to compute 17*23, then answer with just the number.")}
	max := 1024
	resp, err := p.Generate(ctx, provider.Request{Model: testModels[1], Messages: msgs, Tools: tools, MaxTokens: &max})
	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %+v", resp.Message.ToolCalls)
	}
	call := resp.Message.ToolCalls[0]
	var args mulArgs
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		t.Fatalf("arguments %s: %v", call.Arguments, err)
	}
	msgs = append(msgs, resp.Message,
		schema.ToolResultMessage(call.ID, fmt.Sprintf(`{"product":%d}`, args.A*args.B)))
	resp, err = p.Generate(ctx, provider.Request{Model: testModels[1], Messages: msgs, Tools: tools, MaxTokens: &max})
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if got := resp.Message.Text(); !strings.Contains(got, "391") {
		t.Errorf("answer = %q, want 391", got)
	}
}
