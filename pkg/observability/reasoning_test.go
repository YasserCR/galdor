package observability

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// reasoningResp is a response carrying both a clean text answer and a
// reasoning (thinking) part, as ExtractThinkingBlocks would produce.
var reasoningResp = provider.Response{
	Message: schema.Message{
		Role: schema.RoleAssistant,
		Content: []schema.ContentPart{
			schema.TextPart("the answer"),
			schema.ThinkingPart("first I considered X, then Y"),
		},
	},
	StopReason: schema.StopReasonEndTurn,
	Usage:      schema.Usage{InputTokens: 5, OutputTokens: 2},
	Model:      "test-model",
}

// TestInstrumentProvider_CapturesReasoning verifies the thinking parts
// land on gen_ai.output.messages, as reasoning parts, when
// WithCaptureReasoning is on.
func TestInstrumentProvider_CapturesReasoning(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	p := InstrumentProvider(fakeProvider{resp: &reasoningResp}, tr, WithCaptureReasoning(true))

	if _, err := p.Generate(context.Background(), runIDTestReq); err != nil {
		t.Fatal(err)
	}
	_ = tp.ForceFlush(context.Background())

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	got, ok := findAttr(spans[0].Attributes, AttrGenAIOutputMessages)
	if !ok {
		t.Fatalf("gen_ai.output.messages absent: %+v", spans[0].Attributes)
	}
	want := `[{"role":"assistant","parts":[{"type":"reasoning","content":"first I considered X, then Y"}]}]`
	if got != want {
		t.Errorf("gen_ai.output.messages = %s, want %s", got, want)
	}
}

// TestInstrumentProvider_ReasoningOptIn verifies the attribute is
// absent without the flag, even when the message carries a thinking
// part — reasoning must be opt-in.
func TestInstrumentProvider_ReasoningOptIn(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	p := InstrumentProvider(fakeProvider{resp: &reasoningResp}, tr) // no WithCaptureReasoning

	if _, err := p.Generate(context.Background(), runIDTestReq); err != nil {
		t.Fatal(err)
	}
	_ = tp.ForceFlush(context.Background())

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	if _, ok := findAttr(spans[0].Attributes, AttrGenAIOutputMessages); ok {
		t.Error("gen_ai.output.messages should be absent without a capture option")
	}
}

// TestInstrumentProvider_ReasoningIndependentOfContent verifies you can
// capture reasoning without capturing the full prompt/completion.
func TestInstrumentProvider_ReasoningIndependentOfContent(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	p := InstrumentProvider(fakeProvider{resp: &reasoningResp}, tr, WithCaptureReasoning(true))

	if _, err := p.Generate(context.Background(), runIDTestReq); err != nil {
		t.Fatal(err)
	}
	_ = tp.ForceFlush(context.Background())

	attrs := exp.GetSpans()[0].Attributes
	out, ok := findAttr(attrs, AttrGenAIOutputMessages)
	if !ok || !strings.Contains(out, `"type":"reasoning"`) {
		t.Errorf("reasoning should be captured: %s", out)
	}
	if strings.Contains(out, "the answer") {
		t.Errorf("answer text recorded when only WithCaptureReasoning is set: %s", out)
	}
	if _, ok := findAttr(attrs, AttrGenAIInputMessages); ok {
		t.Error("input messages should be absent when only WithCaptureReasoning is set")
	}
}

// TestInstrumentProvider_StreamCapturesReasoning verifies that a
// reasoning-only terminal Message (the streaming-capture shape produced
// by ExtractThinkingBlocks / native reasoning providers) adds a reasoning
// part without displacing the streamed text.
func TestInstrumentProvider_StreamCapturesReasoning(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	tr := tp.Tracer("test")
	inner := &scriptedStream{events: []provider.Event{
		{Type: provider.EventMessageStart, Model: "m"},
		{Type: provider.EventContentDelta, ContentDelta: "the "},
		{Type: provider.EventContentDelta, ContentDelta: "answer"},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonEndTurn,
			Usage: schema.Usage{InputTokens: 4, OutputTokens: 2},
			Message: &schema.Message{
				Role:    schema.RoleAssistant,
				Content: []schema.ContentPart{schema.ThinkingPart("my reasoning")},
			}},
	}}
	p := InstrumentProvider(fakeProvider{stream: inner}, tr,
		WithCaptureContent(true), WithCaptureReasoning(true))
	r, err := p.Stream(context.Background(), provider.Request{Model: "req"})
	if err != nil {
		t.Fatal(err)
	}
	for {
		_, err := r.Recv(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = tp.ForceFlush(context.Background())

	attrs := exp.GetSpans()[0].Attributes
	got, _ := findAttr(attrs, AttrGenAIOutputMessages)
	want := `[{"role":"assistant","parts":[{"type":"reasoning","content":"my reasoning"},{"type":"text","content":"the answer"}]}]`
	if got != want {
		t.Errorf("gen_ai.output.messages = %s, want %s", got, want)
	}
}

// TestInstrumentProvider_InputReasoningOptIn verifies the reasoning of an
// earlier assistant turn, sent back in the request, is recorded in
// gen_ai.input.messages only with WithCaptureReasoning.
func TestInstrumentProvider_InputReasoningOptIn(t *testing.T) {
	t.Parallel()
	thinking := schema.ThinkingPart("private chain of thought")
	thinking.Signature = "sig-1"
	req := provider.Request{
		Model: "test-model",
		Messages: []schema.Message{
			schema.UserMessage("q"),
			{Role: schema.RoleAssistant, Content: []schema.ContentPart{thinking, schema.TextPart("a")}},
			schema.UserMessage("q2"),
		},
	}
	for _, withReasoning := range []bool{false, true} {
		exp, tp := newRecorder(t)
		opts := []InstrumentOption{WithCaptureContent(true)}
		if withReasoning {
			opts = append(opts, WithCaptureReasoning(true))
		}
		p := InstrumentProvider(fakeProvider{resp: &reasoningResp}, tp.Tracer("test"), opts...)
		if _, err := p.Generate(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		_ = tp.ForceFlush(context.Background())
		in, ok := findAttr(exp.GetSpans()[0].Attributes, AttrGenAIInputMessages)
		if !ok {
			t.Fatalf("withReasoning=%v: gen_ai.input.messages absent", withReasoning)
		}
		if got := strings.Contains(in, "private chain of thought"); got != withReasoning {
			t.Errorf("withReasoning=%v: input reasoning recorded = %v: %s", withReasoning, got, in)
		}
		if !strings.Contains(in, `"content":"a"`) {
			t.Errorf("withReasoning=%v: assistant text missing: %s", withReasoning, in)
		}
	}
}
