package eval

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/YasserCR/galdor/internal/judgecall"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// ExactMatch scores 1.0 when strings.TrimSpace(actual) ==
// strings.TrimSpace(case.Expected) and 0.0 otherwise. Useful for
// deterministic tasks (formatting, classification) where there is
// exactly one correct answer.
type ExactMatch struct {
	// CaseSensitive, when false (the default), folds both sides to
	// lowercase before comparing.
	CaseSensitive bool
}

// Name implements Scorer.
func (ExactMatch) Name() string { return "exact_match" }

// Score implements Scorer.
func (e ExactMatch) Score(_ context.Context, c Case, actual string) (Score, error) {
	a := strings.TrimSpace(actual)
	b := strings.TrimSpace(c.Expected)
	if !e.CaseSensitive {
		a = strings.ToLower(a)
		b = strings.ToLower(b)
	}
	if b == "" {
		return Score{Value: 0, Pass: false, Explanation: "Case.Expected is empty"}, nil
	}
	if a == b {
		return Score{Value: 1, Pass: true}, nil
	}
	return Score{Value: 0, Pass: false, Explanation: "actual != expected"}, nil
}

// Contains scores 1.0 when Case.Expected appears as a substring of
// actual (case-insensitive by default). The most forgiving content
// check; good for "did the model mention X?" tasks.
type Contains struct {
	// CaseSensitive defaults to false.
	CaseSensitive bool
}

// Name implements Scorer.
func (Contains) Name() string { return "contains" }

// Score implements Scorer.
func (c Contains) Score(_ context.Context, cs Case, actual string) (Score, error) {
	a := actual
	b := cs.Expected
	if b == "" {
		return Score{Value: 0, Pass: false, Explanation: "Case.Expected is empty"}, nil
	}
	if !c.CaseSensitive {
		a = strings.ToLower(a)
		b = strings.ToLower(b)
	}
	if strings.Contains(a, b) {
		return Score{Value: 1, Pass: true}, nil
	}
	return Score{Value: 0, Pass: false, Explanation: fmt.Sprintf("missing substring %q", cs.Expected)}, nil
}

// Regex scores 1.0 when actual matches Pattern. Compiled lazily on
// first use and memoized. The lazy compile is guarded by a sync.Once
// so a single *Regex instance is safe to share across the runner's
// Parallel worker goroutines.
type Regex struct {
	Pattern string

	once     sync.Once
	compiled *regexp.Regexp
	compErr  error
}

// Name implements Scorer.
func (r *Regex) Name() string { return "regex" }

// Score implements Scorer.
func (r *Regex) Score(_ context.Context, _ Case, actual string) (Score, error) {
	r.once.Do(func() {
		r.compiled, r.compErr = regexp.Compile(r.Pattern)
	})
	if r.compErr != nil {
		return Score{}, fmt.Errorf("regex: compile %q: %w", r.Pattern, r.compErr)
	}
	if r.compiled.MatchString(actual) {
		return Score{Value: 1, Pass: true}, nil
	}
	return Score{Value: 0, Pass: false, Explanation: fmt.Sprintf("no match for /%s/", r.Pattern)}, nil
}

// ScorerFunc adapts a plain function to the Scorer interface. The
// returned Scorer reports the supplied name.
func ScorerFunc(name string, fn func(ctx context.Context, c Case, actual string) (Score, error)) Scorer {
	return scorerFuncAdapter{name: name, fn: fn}
}

type scorerFuncAdapter struct {
	name string
	fn   func(ctx context.Context, c Case, actual string) (Score, error)
}

func (s scorerFuncAdapter) Name() string { return s.name }
func (s scorerFuncAdapter) Score(ctx context.Context, c Case, actual string) (Score, error) {
	return s.fn(ctx, c, actual)
}

// LLMJudge uses a second LLM to score actual against the case's
// Expected (or just against a Rubric for open-ended tasks). The
// judge is asked to reply with a single integer 0..100, which is
// rescaled to [0, 1]; values >= PassThreshold (default 0.7) count
// as a pass.
//
// LLMJudge is intentionally a thin wrapper: callers swap the
// Provider / Model independently from the system under test so the
// judge can be a stronger (or smaller) model than the Subject.
type LLMJudge struct {
	// Provider serves the judge LLM. Required.
	Provider provider.Provider

	// Model is the judge model ID. Required.
	Model string

	// Rubric describes the evaluation criteria. Embedded verbatim
	// in the judge's system prompt. Keep it tight and specific:
	// "Score 100 only when the answer is factually correct AND
	// concise" beats "score the quality".
	Rubric string

	// NameOverride lets callers distinguish multiple LLMJudge
	// scorers in the same report (e.g. "judge_correctness" vs
	// "judge_style"). When empty, Name() returns "llm_judge".
	NameOverride string

	// PassThreshold is the minimum normalized score (in [0, 1])
	// that counts as a pass. Default 0.7.
	PassThreshold float64

	// MaxTokens caps the judge's output, reasoning included. Default
	// 2048: the reply is a number, but a reasoning model thinks before it
	// answers. A judge that runs out of tokens before it gives a score
	// makes Score return an error, not a zero score.
	MaxTokens int
}

// Name implements Scorer.
func (j LLMJudge) Name() string {
	if j.NameOverride != "" {
		return j.NameOverride
	}
	return "llm_judge"
}

// Score implements Scorer.
func (j LLMJudge) Score(ctx context.Context, c Case, actual string) (Score, error) {
	threshold := j.PassThreshold
	if threshold <= 0 {
		threshold = 0.7
	}
	maxTok := j.MaxTokens
	if maxTok <= 0 {
		maxTok = judgecall.DefaultMaxTokens
	}

	sys := strings.TrimSpace(`You are an evaluation judge. Read the candidate answer and rate it on a 0..100 scale where:
  100 = perfect, exactly matches what's expected
   50 = partially correct, on-topic but flawed
    0 = irrelevant or wrong
Respond with ONLY a single integer between 0 and 100. No prose. No punctuation. No code fences.`)
	if j.Rubric != "" {
		sys += "\n\nEvaluation criteria:\n" + j.Rubric
	}
	user := buildJudgeUserPrompt(c, actual)

	resp, cut, err := judgecall.Do(ctx, j.Provider, j.Model, sys, schema.UserMessage(user), maxTok)
	if err != nil {
		return Score{}, fmt.Errorf("llm_judge: %w", err)
	}
	raw := resp.Text()
	n, ok := parseJudgeScore(raw)
	if cut {
		// A reply cut off mid-sentence is no score, whatever numbers it
		// got to: only a score on a line the judge finished counts.
		n, ok = completeLineScore(raw)
	}
	if !ok && cut {
		return Score{}, fmt.Errorf("llm_judge: %w", judgecall.Truncated(maxTok))
	}
	if !ok {
		return Score{Value: 0, Pass: false, Explanation: "could not parse score from judge reply: " + raw}, nil
	}
	value := float64(n) / 100.0
	if value < 0 {
		value = 0
	} else if value > 1 {
		value = 1
	}
	return Score{
		Value:       value,
		Pass:        value >= threshold,
		Explanation: fmt.Sprintf("judge raw=%q score=%d/100 threshold=%.2f", raw, n, threshold),
	}, nil
}

// buildJudgeUserPrompt formats the case + actual for the judge.
// Expected is only shown when it's set.
func buildJudgeUserPrompt(c Case, actual string) string {
	var b strings.Builder
	b.WriteString("INPUT:\n")
	b.WriteString(c.Input)
	if c.Expected != "" {
		b.WriteString("\n\nEXPECTED REFERENCE:\n")
		b.WriteString(c.Expected)
	}
	b.WriteString("\n\nCANDIDATE ANSWER:\n")
	b.WriteString(actual)
	return b.String()
}

// judgeOutOf100 matches a number presented out of 100: "88/100".
var judgeOutOf100 = regexp.MustCompile(`\b(\d{1,3})\s*/\s*100\b`)

// judgePercent matches a percentage: "88%". Prose quotes percentages
// ("memory at 96%", "5xx rate 7.2%"), so one counts as a score only
// when a score label comes right before it, or on a last line of its
// own.
var judgePercent = regexp.MustCompile(`\b(\d{1,3})\s*%`)

// judgeScoreLabel matches a score label at the end of the text before
// a percentage: "Score: ", "rating of ", "I'd give it ".
var judgeScoreLabel = regexp.MustCompile(`(?i)(?:\bscore|\brating|\bgive it)\s*(?:is|of|[:=])?\s*$`)

// judgeIntToken matches a standalone integer: "scored 88" and "answer:
// 88." qualify, but not the digits inside a word such as "v2", "gpt4" or
// "Option2", which the \b anchors exclude.
var judgeIntToken = regexp.MustCompile(`\b\d+\b`)

// parseJudgeScore extracts the judge's intended score in [0, 100] from
// raw. The judge is instructed to reply with a bare integer, so:
//
//   - Fast path: the whole trimmed string is an integer -> use it.
//   - Otherwise, when the last line holds only a score ("95",
//     "Score: 95", "95/100"), use it: a judge that reasons first
//     answers last.
//   - Otherwise prefer an explicit "N/100", or "N%" after a score
//     label ("Score: 88%").
//   - Otherwise fall back to standalone integer tokens other than
//     percentages, but only when they are unambiguous (every token
//     resolves to the same value).
//     Prose like "matches reference 95 ... score 100" or "version 2
//     answer scored 88" yields conflicting tokens; rather than guess
//     wrong (a false pass/fail) we refuse and report a parse failure.
func parseJudgeScore(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	// Fast path: the whole thing is the number.
	if n, err := strconv.Atoi(raw); err == nil {
		return clampScore(n), true
	}
	// A judge that explains itself first ends with the score on a line
	// of its own. That line is the answer, whatever numbers the
	// explanation quotes ("memory at 96%", "deployed at 10:15").
	if n, ok := finalLineScore(raw); ok {
		return clampScore(n), true
	}
	// An explicit score wins: "N/100", or "N%" after a score label. A
	// percentage quoted in prose is not one. If the explicit scores
	// disagree, the reply is ambiguous -> refuse.
	var explicit []string
	for _, m := range judgeOutOf100.FindAllStringSubmatch(raw, -1) {
		explicit = append(explicit, m[1])
	}
	for _, m := range judgePercent.FindAllStringSubmatchIndex(raw, -1) {
		if judgeScoreLabel.MatchString(raw[:m[0]]) {
			explicit = append(explicit, raw[m[2]:m[3]])
		}
	}
	if len(explicit) > 0 {
		first, _ := strconv.Atoi(explicit[0])
		for _, e := range explicit[1:] {
			if v, _ := strconv.Atoi(e); v != first {
				return 0, false
			}
		}
		return clampScore(first), true
	}
	// Fall back to standalone integer tokens, but only if they all
	// agree; conflicting numbers in prose are not safe to guess from.
	// A percentage is a figure the reasoning quotes, not a score.
	toks := judgeIntToken.FindAllString(judgePercent.ReplaceAllString(raw, ""), -1)
	if len(toks) == 0 {
		return 0, false
	}
	first, err := strconv.Atoi(toks[0])
	if err != nil {
		return 0, false
	}
	for _, t := range toks[1:] {
		v, err := strconv.Atoi(t)
		if err != nil || v != first {
			return 0, false
		}
	}
	return clampScore(first), true
}

// judgeScoreLine matches a line that holds only a score: "95",
// "95/100", "95%", "Score: 95", "Final score: 95".
var judgeScoreLine = regexp.MustCompile(`(?i)^(?:(?:final\s+)?score\s*[:=]?\s*)?(\d{1,3})(?:\s*/\s*100|\s*%)?$`)

// finalLineScore returns the score on raw's last line when that line
// holds nothing else, markdown emphasis and a closing period aside.
func finalLineScore(raw string) (int, bool) {
	return lineScore(raw[strings.LastIndexByte(raw, '\n')+1:])
}

// completeLineScore reads the score of a reply cut off by the token
// limit: its last line may be unfinished, so only the lines before it
// count, and they must agree.
func completeLineScore(raw string) (int, bool) {
	lines := strings.Split(strings.TrimLeft(raw, "\n"), "\n")
	score, found := 0, false
	for _, l := range lines[:len(lines)-1] {
		n, ok := lineScore(l)
		switch {
		case !ok:
		case !found:
			score, found = n, true
		case n != score:
			return 0, false
		}
	}
	return clampScore(score), found
}

// lineScore returns the score when line holds only a score, markdown
// emphasis ("**Score:** 92") and a closing period aside.
func lineScore(line string) (int, bool) {
	line = strings.Map(func(r rune) rune {
		if r == '*' || r == '_' || r == '`' {
			return -1
		}
		return r
	}, line)
	m := judgeScoreLine.FindStringSubmatch(strings.Trim(strings.TrimSpace(line), "#. "))
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

func clampScore(n int) int {
	if n < 0 {
		return 0
	}
	if n > 100 {
		return 100
	}
	return n
}
