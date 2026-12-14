//go:build integration

package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// These tests hit real AWS Bedrock and consume tokens. They run only
// under the "integration" build tag AND when the AWS SDK can resolve
// credentials from the default chain (env vars, ~/.aws/credentials,
// IAM role, SSO, etc.). The test model is picked from BEDROCK_TEST_MODEL_ID
// (default: global.anthropic.claude-haiku-4-5-20251001-v1:0, which is cheap).
//
//	export AWS_REGION=us-east-1
//	export AWS_ACCESS_KEY_ID=...
//	export AWS_SECRET_ACCESS_KEY=...
//	# optional:
//	export BEDROCK_TEST_MODEL_ID=global.anthropic.claude-haiku-4-5-20251001-v1:0
//	go test -tags=integration ./providers/bedrock/...
//
// All prompts are minimal and MaxTokens is capped at 32 so a full run
// costs only fractions of a cent on the cheapest Claude Haiku rates.

func newIntegrationProvider(t *testing.T) (*Provider, string) {
	t.Helper()

	// Refuse to attempt the call unless the user has explicitly opted in.
	// We don't want CI runners that happen to have IAM roles to silently
	// burn tokens on every PR.
	if os.Getenv("AWS_ACCESS_KEY_ID") == "" && os.Getenv("AWS_PROFILE") == "" {
		t.Skip("AWS_ACCESS_KEY_ID / AWS_PROFILE not set; skipping Bedrock integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		t.Fatalf("LoadDefaultConfig: %v", err)
	}
	if awsCfg.Region == "" {
		t.Skip("AWS region not configured; skipping")
	}

	p, err := New(Config{AWS: awsCfg})
	if err != nil {
		t.Fatal(err)
	}

	model := os.Getenv("BEDROCK_TEST_MODEL_ID")
	if model == "" {
		model = "global.anthropic.claude-haiku-4-5-20251001-v1:0"
	}
	return p, model
}

func smallMaxTokens() *int {
	v := 32
	return &v
}

func TestIntegration_GenerateBasic(t *testing.T) {
	p, model := newIntegrationProvider(t)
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
	if resp.Message.Text() == "" {
		t.Fatal("empty reply")
	}
	t.Logf("model=%s reply=%q stop=%s in=%d out=%d",
		model, resp.Message.Text(), resp.StopReason,
		resp.Usage.InputTokens, resp.Usage.OutputTokens)
	if resp.Usage.InputTokens == 0 || resp.Usage.OutputTokens == 0 {
		t.Errorf("Usage not reported: %+v", resp.Usage)
	}
}

func TestIntegration_Stream(t *testing.T) {
	p, model := newIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	stream, err := p.Stream(ctx, provider.Request{
		Model:     model,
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

// TestIntegration_StreamReasoning is the end-to-end confirmation of audit
// C2: a streamed request with Reasoning.Enabled must actually produce a
// reasoning (thinking) block. Before the fix, ConverseStreamInput dropped
// AdditionalModelRequestFields, so reasoning_config never reached Bedrock
// and no thinking block was streamed.
//
// Opt-in and separate from the default model because it needs an
// extended-thinking-capable model and burns more tokens:
//
//	export BEDROCK_TEST_REASONING_MODEL_ID=global.anthropic.claude-haiku-4-5-20251001-v1:0
//	go test -tags=integration -run TestIntegration_StreamReasoning ./providers/bedrock/...
func TestIntegration_StreamReasoning(t *testing.T) {
	model := os.Getenv("BEDROCK_TEST_REASONING_MODEL_ID")
	if model == "" {
		t.Skip("BEDROCK_TEST_REASONING_MODEL_ID not set; skipping reasoning-stream confirmation")
	}
	p, _ := newIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	stream, err := p.Stream(ctx, provider.Request{
		Model:     model,
		Reasoning: &provider.ReasoningConfig{Enabled: true, Budget: 1024},
		Messages: []schema.Message{
			schema.UserMessage("What is 17 * 23? Think step by step, then give the number."),
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()

	var thinking string
	for {
		ev, err := stream.Recv(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Recv: %v", err)
		}
		if ev.Type == provider.EventMessageStop && ev.Message != nil {
			for _, part := range ev.Message.Content {
				if part.Type == schema.ContentTypeThinking {
					thinking = part.Text
				}
			}
		}
	}
	if thinking == "" {
		t.Fatal("no reasoning block in the streamed response (regression of C2: reasoning_config dropped on the stream path)")
	}
	t.Logf("streamed reasoning (%d chars): %.80q...", len(thinking), thinking)
}

// TestIntegration_AdaptiveReasoningToolRoundTrip runs a tool call with
// adaptive thinking on a Claude 4.6+ model, then sends the result back
// with the assistant turn's reasoning blocks. Opt-in, like the test above:
//
//	export BEDROCK_TEST_ADAPTIVE_MODEL_ID=global.anthropic.claude-sonnet-5-5
//	go test -tags=integration -run TestIntegration_AdaptiveReasoningToolRoundTrip ./providers/bedrock/...
func TestIntegration_AdaptiveReasoningToolRoundTrip(t *testing.T) {
	model := os.Getenv("BEDROCK_TEST_ADAPTIVE_MODEL_ID")
	if model == "" {
		t.Skip("BEDROCK_TEST_ADAPTIVE_MODEL_ID not set; skipping adaptive reasoning round trip")
	}
	p, _ := newIntegrationProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	maxTokens := 4096
	req := provider.Request{
		Model:      model,
		MaxTokens:  &maxTokens,
		Reasoning:  &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortHigh},
		ToolChoice: provider.ToolChoiceRequired,
		Tools: []schema.ToolDef{{
			Name:        "get_weather",
			Description: "Current weather for a city.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}},
		Messages: []schema.Message{schema.UserMessage(
			"Which South American capital starts with L and has 4 letters? Get its weather with the tool, then answer in one sentence.")},
	}
	first, err := p.Generate(ctx, req)
	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if len(first.Message.ToolCalls) == 0 {
		t.Fatalf("first turn made no tool call (stop=%q)", first.StopReason)
	}
	req.ToolChoice = provider.ToolChoiceAuto
	req.Messages = append(req.Messages, first.Message)
	for _, tc := range first.Message.ToolCalls {
		req.Messages = append(req.Messages, schema.ToolResultMessage(tc.ID, "22C and sunny"))
	}
	second, err := p.Generate(ctx, req)
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if second.Message.Text() == "" {
		t.Fatalf("empty answer (stop=%q)", second.StopReason)
	}
	t.Logf("answer: %s", second.Message.Text())
}
