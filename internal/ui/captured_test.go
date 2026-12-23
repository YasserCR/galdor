package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/internal/store"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestReadCaptured_UndecodablePayloadsKeptRaw(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		attrs          map[string]any
		wantPrompt     string
		wantCompletion string
	}{
		{
			name:       "legacy prompt",
			attrs:      map[string]any{"gen_ai.prompt": "{not a list"},
			wantPrompt: "{not a list",
		},
		{
			name:           "output messages",
			attrs:          map[string]any{"gen_ai.output.messages": "garbled"},
			wantCompletion: "garbled",
		},
		{
			name:           "legacy completion",
			attrs:          map[string]any{"gen_ai.completion": "[1,2"},
			wantCompletion: "[1,2",
		},
	}
	for _, c := range cases {
		got := readCaptured(c.attrs)
		if got.promptRaw != c.wantPrompt || got.completionRaw != c.wantCompletion {
			t.Errorf("%s: raw = %q / %q, want %q / %q", c.name, got.promptRaw, got.completionRaw, c.wantPrompt, c.wantCompletion)
		}
		if got.prompt != nil || got.completion != nil {
			t.Errorf("%s: decoded fields must stay empty, got %+v / %+v", c.name, got.prompt, got.completion)
		}
		if !got.any() {
			t.Errorf("%s: any() = false, want true for raw content", c.name)
		}
	}
}

func TestReadCaptured_LegacyReasoningAlone(t *testing.T) {
	t.Parallel()
	got := readCaptured(map[string]any{"gen_ai.reasoning": `["step one","step two"]`})
	if got.completion == nil {
		t.Fatal("reasoning alone must still produce a completion")
	}
	if got.completion.Role != schema.RoleAssistant {
		t.Errorf("role = %q, want assistant", got.completion.Role)
	}
	turn := renderTurn(*got.completion)
	if turn.Text != "" || turn.Reasoning != "step one\nstep two" {
		t.Errorf("turn = %+v, want only the two reasoning parts", turn)
	}

	for _, bad := range []string{"not json", "[]"} {
		if c := readCaptured(map[string]any{"gen_ai.reasoning": bad}); c.any() {
			t.Errorf("reasoning %q should be ignored, got %+v", bad, c)
		}
	}
	if (capturedContent{}).any() {
		t.Error("empty capturedContent must report any() = false")
	}
}

// Steps view: raw payloads render as "raw" turns, and a node span without
// galdor.node.name falls back to its span name.
func TestBuildStepsView_RawCapturesAndUnnamedNode(t *testing.T) {
	t.Parallel()
	spans := []store.Span{
		{SpanID: "n", Name: "galdor.graph.node", StartTimeUnixNano: 1, EndTimeUnixNano: 10, StatusCode: "error"},
		{SpanID: "g", ParentSpanID: "n", Name: "chat m", StartTimeUnixNano: 2, EndTimeUnixNano: 9,
			StatusCode: "error",
			Attributes: map[string]any{
				"gen_ai.operation.name":  "chat",
				"gen_ai.request.model":   "m-request",
				"gen_ai.input.messages":  "raw prompt",
				"gen_ai.output.messages": "raw completion",
			}},
	}
	view := buildStepsView(spans, "r")
	if len(view.Steps) != 1 {
		t.Fatalf("steps = %d, want 1", len(view.Steps))
	}
	step := view.Steps[0]
	if step.NodeName != "galdor.graph.node" || step.StatusOK {
		t.Errorf("step = name %q ok %v, want span-name fallback and not ok", step.NodeName, step.StatusOK)
	}
	if len(step.Provider) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(step.Provider))
	}
	pc := step.Provider[0]
	if pc.Model != "m-request" || pc.StatusOK || !pc.HasCaptured {
		t.Errorf("provider call = %+v", pc)
	}
	if len(pc.Prompt) != 1 || pc.Prompt[0] != (renderedTurn{Role: "raw", Text: "raw prompt"}) {
		t.Errorf("prompt = %+v, want one raw turn", pc.Prompt)
	}
	if pc.Completion == nil || *pc.Completion != (renderedTurn{Role: "raw", Text: "raw completion"}) {
		t.Errorf("completion = %+v, want a raw turn", pc.Completion)
	}
	if !view.HasCaptured || view.ReplayHint != "" {
		t.Errorf("HasCaptured = %v, ReplayHint = %q; want true and no hint", view.HasCaptured, view.ReplayHint)
	}
}

func TestHandleRunSteps_RendersRawTurns(t *testing.T) {
	t.Parallel()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "traces.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if insErr := s.InsertSpans(context.Background(), []store.Span{
		{SpanID: "n", TraceID: "t", Name: "galdor.graph.node", RunID: "r", StartTimeUnixNano: 1, EndTimeUnixNano: 10,
			Attributes: map[string]any{"galdor.run.id": "r"}},
		{SpanID: "g", TraceID: "t", ParentSpanID: "n", Name: "chat m", StartTimeUnixNano: 2, EndTimeUnixNano: 9,
			Attributes: map[string]any{"gen_ai.operation.name": "chat", "gen_ai.input.messages": "<raw prompt>"}},
	}); insErr != nil {
		t.Fatal(insErr)
	}
	srv, err := NewServer(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, loopbackReq(http.MethodGet, "/runs/r/steps", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`<span class="turn-role">raw</span>`, "&lt;raw prompt&gt;", "galdor.graph.node"} {
		if !strings.Contains(body, want) {
			t.Errorf("steps page missing %q", want)
		}
	}
	if strings.Contains(body, "<raw prompt>") {
		t.Error("raw captured content must be HTML-escaped")
	}
}
