package eval_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/eval"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestScorerNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		s    eval.Scorer
		want string
	}{
		{eval.ExactMatch{}, "exact_match"},
		{eval.Contains{}, "contains"},
		{&eval.Regex{Pattern: "x"}, "regex"},
		{eval.LLMJudge{}, "llm_judge"},
		{eval.LLMJudge{NameOverride: "judge_style"}, "judge_style"},
	}
	for _, tc := range cases {
		if got := tc.s.Name(); got != tc.want {
			t.Errorf("Name = %q, want %q", got, tc.want)
		}
	}
}

func TestLLMJudge_EdgeReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		reply     string
		wantValue float64
		wantPass  bool
		wantParse bool
	}{
		{"empty reply", "", 0, false, false},
		{"negative score clamps to zero", "-5", 0, false, true},
		{"score at a custom threshold", "50", 0.5, true, true},
		{"integer too large to parse", "token 99999999999999999999999", 0, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			judge := eval.LLMJudge{
				Provider:      &scriptedProvider{Reply: schema.AssistantMessage(tc.reply)},
				Model:         "judge",
				PassThreshold: 0.5,
			}
			got, err := judge.Score(context.Background(), eval.Case{Input: "q"}, "a")
			if err != nil {
				t.Fatal(err)
			}
			if got.Value != tc.wantValue || got.Pass != tc.wantPass {
				t.Errorf("score = %+v, want value %v pass %v", got, tc.wantValue, tc.wantPass)
			}
			unparsed := strings.HasPrefix(got.Explanation, "could not parse score")
			if unparsed == tc.wantParse {
				t.Errorf("explanation = %q, parsed want %v", got.Explanation, tc.wantParse)
			}
		})
	}
}

// A cut-off reply whose finished lines give two different scores has
// no score: it is a truncation error.
func TestLLMJudge_TruncatedReplyWithConflictingScores(t *testing.T) {
	t.Parallel()
	_, err := eval.LLMJudge{
		Provider: &truncatingJudge{text: "Score: 80\nScore: 60\nOn second thought the"},
		Model:    "x",
	}.Score(context.Background(), eval.Case{Input: "q"}, "a")
	if err == nil || !strings.Contains(err.Error(), "MaxTokens") {
		t.Fatalf("err = %v, want a truncation error", err)
	}
}

func TestLLMJudge_ProviderErrorIsWrapped(t *testing.T) {
	t.Parallel()
	boom := errors.New("judge offline")
	_, err := eval.LLMJudge{Provider: &failingJudge{err: boom}, Model: "x"}.
		Score(context.Background(), eval.Case{Input: "q"}, "a")
	if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "llm_judge:") {
		t.Fatalf("err = %v, want a wrapped provider error", err)
	}
}

// failingJudge fails every Generate call with err.
type failingJudge struct {
	scriptedProvider
	err error
}

func (p *failingJudge) Generate(context.Context, provider.Request) (*provider.Response, error) {
	return nil, p.err
}
