package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/YasserCR/galdor/pkg/guardrail"
	"github.com/YasserCR/galdor/pkg/schema"
)

// secretPatterns are credentials the reviewer refuses to send to a
// model. The guard names what it found and where, never the value.
var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"an AWS access key ID", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"a private key", regexp.MustCompile(`-----BEGIN ([A-Z]+ )?PRIVATE KEY-----`)},
	{"a GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`)},
	{"a Slack token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{"a hard-coded secret", regexp.MustCompile(`(?i)(secret|password|passwd|api_?key|token)\w*\s*[:=]+\s*"[^"\s]{12,}"`)},
}

// secretGuard blocks a diff that adds a credential, before any model
// sees it.
var secretGuard = guardrail.InputGuardFunc{
	ID: "secrets",
	Check: func(_ context.Context, msg schema.Message) error {
		lines, err := parseDiff(msg.Text())
		if err != nil {
			return err
		}
		var found []string
		for _, l := range lines {
			for _, p := range secretPatterns {
				if p.re.MatchString(l.Text) {
					found = append(found, fmt.Sprintf("%s:%d adds %s", l.File, l.Line, p.name))
					break
				}
			}
		}
		if len(found) > 0 {
			return fmt.Errorf("%s; remove it, rotate it, and review again", strings.Join(found, "; "))
		}
		return nil
	},
}

// Finding is one problem the reviewer reports.
type Finding struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Severity   string `json:"severity"`
	Skill      string `json:"skill,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// Review is the reviewer's answer.
type Review struct {
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

var severities = []string{"high", "medium", "low"}

// parseReview reads a review from a model's answer, which may wrap the
// JSON in a code fence.
func parseReview(text string) (Review, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```json")
		text = strings.TrimPrefix(text, "```")
		text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	}
	var r Review
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Review{}, fmt.Errorf("the answer is not a review in the required JSON shape: %w", err)
	}
	if r.Findings == nil {
		return Review{}, errors.New(`the review has no "findings" list`)
	}
	return r, nil
}

// groundingGuard checks the reviewer's answer: it must be a review in
// the required shape, and every finding must point at a line the diff
// adds. Messages that only call tools pass.
func groundingGuard(added []addedLine) guardrail.OutputGuard {
	return guardrail.OutputGuardFunc{
		ID: "grounded-review",
		Check: func(_ context.Context, msg schema.Message) error {
			if len(msg.ToolCalls) > 0 {
				return nil
			}
			r, err := parseReview(msg.Text())
			if err != nil {
				return err
			}
			for _, f := range r.Findings {
				if !slices.Contains(severities, f.Severity) {
					return fmt.Errorf("finding at %s:%d has severity %q; want high, medium or low", f.File, f.Line, f.Severity)
				}
				if !slices.ContainsFunc(added, func(l addedLine) bool { return l.File == f.File && l.Line == f.Line }) {
					return fmt.Errorf("finding at %s:%d is not on a line the diff adds", f.File, f.Line)
				}
			}
			return nil
		},
	}
}
