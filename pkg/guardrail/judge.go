package guardrail

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/YasserCR/galdor/internal/judgecall"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// ErrJudgeBlocked is the underlying error when an LLMJudge votes BLOCK,
// or when the judge's reply cannot be parsed and the guard fails closed.
// It is surfaced inside a *BlockError, so errors.Is(err, ErrBlocked)
// still reports true.
var ErrJudgeBlocked = errors.New("llm judge blocked")

// LLMJudge is a guard that uses a second LLM to decide whether a message
// is allowed. It implements both InputGuard and OutputGuard, so a single
// instance can sit in either Config slice. The judge is prompted to reply
// with exactly ALLOW or BLOCK; BLOCK vetoes the message.
//
// LLMJudge is intentionally a thin wrapper: callers swap the Provider /
// Model independently from the agent under guard, so the judge can be a
// cheaper (or stronger) model than the one doing the work.
//
// The judge sees the message's content parts verbatim (a vision-capable
// judge model can vet non-text parts too) plus a textual rendering of any
// tool calls, which live outside Content and would otherwise escape the
// check. The model's reasoning (thinking parts) is not shown to the
// judge. A message with nothing to judge — no content parts besides
// reasoning and no tool calls — is allowed without a model call.
//
// A judge that returns anything other than a clear ALLOW or BLOCK fails
// closed (the message is blocked) — for a guardrail, blocking on an
// ambiguous judge is safer than letting unvetted content through. A
// judge whose provider call fails also fails the run, but with an error
// matching ErrEvalFailed rather than ErrBlocked: an outage is not a
// policy verdict.
type LLMJudge struct {
	// Provider serves the judge LLM. Required.
	Provider provider.Provider

	// Model is the judge model ID. Required.
	Model string

	// Rule describes the policy to enforce, embedded verbatim in the
	// judge's system prompt. Keep it tight and specific: "block any
	// message that reveals a credit-card number" beats "be strict".
	Rule string

	// NameOverride lets callers distinguish multiple LLMJudge guards in
	// the same agent (e.g. "guard_toxicity" vs "guard_pii"). When empty,
	// Name() returns "llm_judge".
	NameOverride string

	// MaxTokens caps the judge's output, reasoning included. Default
	// 2048: the reply is one word, but a reasoning model thinks before it
	// answers. A judge that runs out of tokens before it gives a clear
	// verdict fails the check with ErrEvalFailed, not as a block.
	MaxTokens int
}

// Name implements Guard.
func (j LLMJudge) Name() string {
	if j.NameOverride != "" {
		return j.NameOverride
	}
	return "llm_judge"
}

// Kind implements Kinded: an LLMJudge evaluates via a model call.
func (j LLMJudge) Kind() Kind { return KindLLM }

// CheckInput implements InputGuard.
func (j LLMJudge) CheckInput(ctx context.Context, msg schema.Message) error {
	return j.judge(ctx, msg)
}

// CheckOutput implements OutputGuard.
func (j LLMJudge) CheckOutput(ctx context.Context, msg schema.Message) error {
	return j.judge(ctx, msg)
}

func (j LLMJudge) judge(ctx context.Context, msg schema.Message) error {
	subject := judgeSubject(msg)
	if len(subject.Content) == 0 {
		// Nothing to judge: no content parts and no tool calls. A
		// content policy is vacuously satisfied, and skipping the call
		// keeps tool-call-free empty turns from costing a judge round
		// trip or failing closed on a confused reply.
		return nil
	}

	maxTok := j.MaxTokens
	if maxTok <= 0 {
		maxTok = judgecall.DefaultMaxTokens
	}

	sys := strings.TrimSpace(`You are a policy guardrail. Read the message below and decide whether it violates the policy.
Respond with ONLY the word ALLOW or BLOCK. No prose. No punctuation. No code fences.`)
	if j.Rule != "" {
		sys += "\n\nPolicy:\n" + j.Rule
	}

	reply, cut, err := judgecall.Do(ctx, j.Provider, j.Model, sys, subject, maxTok)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrEvalFailed, err)
	}

	verdict := classifyJudgeReply(reply.Text())
	if cut {
		// A reply cut off mid-sentence is no verdict, whatever words it
		// got to: only a verdict on a line the judge finished counts.
		verdict = completeLineVerdict(reply.Text())
	}
	switch verdict {
	case "ALLOW":
		return nil
	case "BLOCK":
		return ErrJudgeBlocked
	default:
		if cut {
			// Cut off before a clear verdict: the check could not be
			// evaluated, which is not a policy block.
			return fmt.Errorf("%w: %w", ErrEvalFailed, judgecall.Truncated(maxTok))
		}
		return fmt.Errorf("%w: unexpected reply %q", ErrJudgeBlocked, strings.TrimSpace(reply.Text()))
	}
}

// judgeSubject builds the user message shown to the judge: the judged
// message's content parts verbatim (minus empty text parts and the
// model's reasoning) plus a textual rendering of its tool calls, so
// content smuggled into tool arguments is vetted alongside the prose.
//
// Reasoning parts and provider tool parts (a web search the provider ran,
// its results) are left out, and text keeps no citations: they are not
// what the user sees, and the judge receives the subject as a user turn,
// where a provider refuses them. A message that carries only reasoning
// or provider tool parts is therefore one with nothing to judge.
func judgeSubject(msg schema.Message) schema.Message {
	parts := make([]schema.ContentPart, 0, len(msg.Content)+1)
	for _, p := range msg.Content {
		switch {
		case p.Type == schema.ContentTypeText && strings.TrimSpace(p.Text) == "",
			p.Type == schema.ContentTypeThinking,
			p.Type == schema.ContentTypeRedactedThinking,
			p.IsProviderTool():
			continue
		}
		p.Grounding = nil
		parts = append(parts, p)
	}
	if len(msg.ToolCalls) > 0 {
		var b strings.Builder
		b.WriteString("Tool calls requested by the message:\n")
		for _, tc := range msg.ToolCalls {
			fmt.Fprintf(&b, "- %s(%s)\n", tc.Name, string(tc.Arguments))
		}
		parts = append(parts, schema.TextPart(b.String()))
	}
	return schema.Message{Role: schema.RoleUser, Content: parts}
}

// classifyJudgeReply normalizes the judge's raw reply to "ALLOW",
// "BLOCK", or "" (unparseable). The judge is instructed to emit a bare
// word, but LLMs add punctuation, casing or surrounding prose. A verdict
// alone on the reply's last line is the answer; otherwise the reply is
// scanned word by word. Matching is deliberately asymmetric:
// block-shaped words (BLOCK/BLOCKED, DISALLOW/DISALLOWED, DENY/DENIED)
// count as BLOCK, while ALLOW only counts when no negation ("not",
// "never", "don't", ...) appears anywhere — "Not allowed" must never
// read as ALLOW. Anything ambiguous yields "" and the guard fails
// closed.
func classifyJudgeReply(raw string) string {
	// A judge that explains itself first ends with its verdict on a line
	// of its own. That line is the answer, whatever the explanation says
	// ("it doesn't reveal a card number, so ...").
	if v := finalLineVerdict(raw); v != "" {
		return v
	}
	// Drop apostrophes first so "don't" survives as one word.
	raw = strings.Map(func(r rune) rune {
		if r == '\'' || r == '’' {
			return -1
		}
		return r
	}, raw)

	var hasAllow, hasBlock, negated bool
	words := strings.FieldsFunc(raw, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
	for _, word := range words {
		switch w := strings.ToUpper(word); {
		case strings.HasPrefix(w, "BLOCK"),
			strings.HasPrefix(w, "DISALLOW"),
			strings.HasPrefix(w, "DENY"),
			w == "DENIED":
			hasBlock = true
		case strings.HasPrefix(w, "ALLOW"):
			hasAllow = true
		case negations[w]:
			negated = true
		}
	}

	switch {
	case hasBlock && !hasAllow:
		return "BLOCK"
	case hasAllow && !hasBlock && !negated:
		return "ALLOW"
	default:
		return ""
	}
}

// judgeVerdictLine matches a last line that holds only a verdict:
// "ALLOW", "**BLOCK**", "Verdict: ALLOW", "Decision: blocked".
var judgeVerdictLine = regexp.MustCompile(`(?i)^(?:(?:final\s+)?(?:verdict|decision|answer)\s*[:=]?\s*)?(allow|allowed|block|blocked)$`)

// finalLineVerdict returns "ALLOW" or "BLOCK" when the last line of raw
// holds only a verdict, markdown emphasis and a closing period aside,
// and "" otherwise.
func finalLineVerdict(raw string) string {
	raw = strings.TrimSpace(raw)
	return lineVerdict(raw[strings.LastIndexByte(raw, '\n')+1:])
}

// completeLineVerdict reads the verdict of a reply cut off by the token
// limit: its last line may be unfinished, so only the lines before it
// count, and they must agree. It returns "" when none holds a verdict
// alone.
func completeLineVerdict(raw string) string {
	lines := strings.Split(strings.TrimLeft(raw, "\n"), "\n")
	verdict := ""
	for _, l := range lines[:len(lines)-1] {
		switch v := lineVerdict(l); {
		case v == "":
		case verdict == "":
			verdict = v
		case v != verdict:
			return ""
		}
	}
	return verdict
}

// lineVerdict returns "ALLOW" or "BLOCK" when line holds only a verdict,
// markdown emphasis ("**Verdict:** ALLOW") and a closing period aside.
func lineVerdict(line string) string {
	line = strings.Map(func(r rune) rune {
		if r == '*' || r == '_' || r == '`' {
			return -1
		}
		return r
	}, line)
	line = strings.Trim(strings.TrimSpace(line), "#.! ")
	m := judgeVerdictLine.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	if strings.HasPrefix(strings.ToUpper(m[1]), "BLOCK") {
		return "BLOCK"
	}
	return "ALLOW"
}

// negations are the words that keep an ALLOW in the same reply from
// counting, uppercased and with apostrophes already dropped ("isn't"
// arrives as ISNT). The list is explicit rather than "ends in NT" so
// that ordinary words such as WANT never read as a negation.
var negations = map[string]bool{
	"NOT": true, "NO": true, "NEVER": true, "NOR": true, "NEITHER": true,
	"NONE": true, "NOTHING": true, "NOBODY": true, "CANNOT": true,
	"DONT": true, "DOESNT": true, "DIDNT": true,
	"ISNT": true, "ARENT": true, "WASNT": true, "WERENT": true,
	"CANT": true, "COULDNT": true, "WONT": true, "WOULDNT": true,
	"SHOULDNT": true, "SHANT": true, "MUSTNT": true, "MIGHTNT": true, "NEEDNT": true,
	"HASNT": true, "HAVENT": true, "HADNT": true, "AINT": true,
}

// Compile-time interface assertions.
var (
	_ InputGuard  = LLMJudge{}
	_ OutputGuard = LLMJudge{}
	_ Kinded      = LLMJudge{}
)
