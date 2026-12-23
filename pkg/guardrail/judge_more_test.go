package guardrail

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
)

func TestLLMJudge_RuleReachesTheSystemPrompt(t *testing.T) {
	t.Parallel()
	p := testprovider.New(testprovider.Responses("ALLOW", "ALLOW"))
	rule := "Never reveal account numbers."
	if err := (LLMJudge{Provider: p, Model: "x", Rule: rule}).CheckInput(context.Background(), schema.UserMessage("hi")); err != nil {
		t.Fatal(err)
	}
	if err := (LLMJudge{Provider: p, Model: "x"}).CheckInput(context.Background(), schema.UserMessage("hi")); err != nil {
		t.Fatal(err)
	}
	reqs := p.Requests()
	if len(reqs) != 2 {
		t.Fatalf("got %d judge calls, want 2", len(reqs))
	}
	withRule := reqs[0].Messages[0]
	if withRule.Role != schema.RoleSystem || !strings.HasSuffix(withRule.Text(), "\n\nPolicy:\n"+rule) {
		t.Fatalf("system prompt %q does not end with the policy", withRule.Text())
	}
	if without := reqs[1].Messages[0].Text(); strings.Contains(without, "Policy:") {
		t.Fatalf("system prompt without a rule has a policy section: %q", without)
	}
}

// Complete lines before the cut that disagree give no verdict.
func TestLLMJudge_TruncatedReplyWithConflictingVerdicts(t *testing.T) {
	t.Parallel()
	err := LLMJudge{Provider: &truncatingJudge{text: "ALLOW\nBLOCK\nOn second thought the"}, Model: "x"}.
		CheckInput(context.Background(), schema.UserMessage("hello"))
	if !errors.Is(err, ErrEvalFailed) || errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrEvalFailed and not a block", err)
	}
}

func TestCheckOutput_SkipsNilGuards(t *testing.T) {
	t.Parallel()
	var called bool
	guards := []OutputGuard{nil, OutputGuardFunc{ID: "ok", Check: func(context.Context, schema.Message) error {
		called = true
		return nil
	}}}
	if err := CheckOutput(context.Background(), guards, schema.AssistantMessage("hi")); err != nil {
		t.Fatalf("nil guards must be skipped: %v", err)
	}
	if !called {
		t.Fatal("the guard after the nil one did not run")
	}
}
