package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/guardrail"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/skill"
	"github.com/YasserCR/galdor/pkg/tool"
)

const basePrompt = `You review code changes. The user message is a unified diff, followed by the lines it adds with their file and line number in the new file.

Before reviewing, load every skill whose description matches the diff, and follow its instructions. Report only problems on lines the diff adds (the lines that start with +), with the file and line number the list gives for that line. Do not report style preferences.

Reply with only a JSON object, with no prose around it and no code fence:
{"summary": "one or two sentences", "findings": [{"file": "path/in/diff.go", "line": 12, "severity": "high", "skill": "skill-name", "message": "what is wrong and why it matters", "suggestion": "how to fix it"}]}

severity is high, medium or low. An empty findings list is the right answer for a diff with no problems.`

// Reviewer reviews diffs with an agent that loads review skills on
// demand.
type Reviewer struct {
	cfg    agent.Config
	system string
	skills *skill.Set
}

// NewReviewer loads the skills under skillsDir and builds the reviewer.
func NewReviewer(p provider.Provider, model, skillsDir string) (*Reviewer, error) {
	skills, err := skill.Scan(skillsDir)
	if err != nil {
		return nil, err
	}
	if skills.Len() == 0 {
		return nil, fmt.Errorf("no skills under %s", skillsDir)
	}
	reg, err := tool.NewRegistry(skills.Tools()...)
	if err != nil {
		return nil, err
	}
	return &Reviewer{
		cfg: agent.Config{
			Provider:      p,
			Model:         model,
			Tools:         reg,
			MaxIterations: 8,
			InputGuards:   []guardrail.InputGuard{secretGuard},
		},
		system: basePrompt + "\n\n" + skills.Prompt(),
		skills: skills,
	}, nil
}

// Skills returns the skills the reviewer can load.
func (r *Reviewer) Skills() *skill.Set { return r.skills }

// ErrSecret matches a review refused because the diff adds a credential.
var ErrSecret = errors.New("the diff adds a credential")

// Review reviews diff. A diff that adds a credential is refused with an
// error matching ErrSecret, and no model sees it.
func (r *Reviewer) Review(ctx context.Context, diff string) (Review, error) {
	added, err := parseDiff(diff)
	if err != nil {
		return Review{}, err
	}
	if len(added) == 0 {
		return Review{Summary: "The diff adds no lines.", Findings: []Finding{}}, nil
	}
	cfg := r.cfg
	cfg.OutputGuards = []guardrail.OutputGuard{groundingGuard(added)}
	out, err := agent.Run(ctx, cfg, withLineNumbers(diff, added), r.system)
	if err != nil {
		var block *guardrail.BlockError
		if errors.As(err, &block) && block.Guard == secretGuard.ID {
			return Review{}, fmt.Errorf("%w: %w", ErrSecret, block.Err)
		}
		return Review{}, err
	}
	return parseReview(out)
}
