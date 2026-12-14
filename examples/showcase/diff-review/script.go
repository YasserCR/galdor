package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// scripted stands in for a model when no live provider is configured.
// It loads the skills a diff calls for, one per turn, then reviews the
// diff with a few fixed rules. It also answers the eval's judge.
var scripted = kit.Script(func(req provider.Request) (*provider.Response, error) {
	var system, user string
	activated := map[string]bool{}
	for _, m := range req.Messages {
		switch m.Role {
		case schema.RoleSystem:
			system += m.Text()
		case schema.RoleUser:
			user = m.Text()
		}
		for _, c := range m.ToolCalls {
			var in struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(c.Arguments, &in)
			activated[in.Name] = true
		}
	}
	if strings.Contains(system, "evaluation judge") {
		return judge(user), nil
	}

	added, err := parseDiff(user)
	if err != nil {
		return nil, err
	}
	for _, s := range skillsFor(added) {
		if !activated[s] {
			return kit.Call("call_"+s, "activate_skill", map[string]string{"name": s}), nil
		}
	}
	raw, err := json.Marshal(review(added))
	if err != nil {
		return nil, err
	}
	return kit.Reply(string(raw)), nil
})

func skillsFor(added []addedLine) []string {
	var text strings.Builder
	for _, l := range added {
		text.WriteString(l.Text + "\n")
	}
	t := text.String()
	var out []string
	if strings.Contains(t, "SELECT ") || strings.Contains(t, "Query") || strings.Contains(t, "Exec") {
		out = append(out, "sql-safety")
	}
	if strings.Contains(t, "go func") {
		out = append(out, "concurrency")
	}
	if strings.Contains(t, "err") || strings.Contains(t, "_ =") {
		out = append(out, "go-errors")
	}
	return out
}

var (
	sqlFormatRe = regexp.MustCompile(`fmt\.Sprintf\("(SELECT|INSERT|UPDATE|DELETE) `)
	ignoredRe   = regexp.MustCompile(`^\s*_\s*=\s*[\w.]+\.(\w+)\(`)
	mapWriteRe  = regexp.MustCompile(`^\s*[\w.]+\[\w+\]\s*=`)
)

func review(added []addedLine) Review {
	r := Review{Findings: []Finding{}}
	inGoroutine, locked := false, false
	for _, l := range added {
		if strings.Contains(l.Text, "go func") {
			inGoroutine = true
		}
		if strings.Contains(l.Text, ".Lock()") {
			locked = true
		}
		switch {
		case sqlFormatRe.MatchString(l.Text):
			r.Findings = append(r.Findings, Finding{
				File: l.File, Line: l.Line, Severity: "high", Skill: "sql-safety",
				Message:    "The query is built with fmt.Sprintf from a caller's value, so the value can change the SQL: injection.",
				Suggestion: "Use a placeholder and pass the value as an argument: QueryContext(ctx, `... LIKE $1`, prefix+\"%\").",
			})
		case ignoredRe.MatchString(l.Text):
			call := ignoredRe.FindStringSubmatch(l.Text)[1]
			sev := "medium"
			if slices.Contains([]string{"Commit", "Write", "Close", "Sync"}, call) {
				sev = "high"
			}
			r.Findings = append(r.Findings, Finding{
				File: l.File, Line: l.Line, Severity: sev, Skill: "go-errors",
				Message:    fmt.Sprintf("The error from %s is discarded: if it fails, the function still reports success.", call),
				Suggestion: fmt.Sprintf("Return it: if err := ...%s(); err != nil { return fmt.Errorf(\"...: %%w\", err) }.", call),
			})
		case inGoroutine && !locked && mapWriteRe.MatchString(l.Text):
			r.Findings = append(r.Findings, Finding{
				File: l.File, Line: l.Line, Severity: "high", Skill: "concurrency",
				Message:    "Goroutines write the same map without holding the mutex: a data race that can crash the program.",
				Suggestion: "Hold c.mu around the write, or collect results on a channel and write them from one goroutine.",
			})
		}
	}
	switch n := len(r.Findings); n {
	case 0:
		r.Summary = "No problems found in the added lines."
	case 1:
		r.Summary = "One problem: " + r.Findings[0].Message
	default:
		r.Summary = fmt.Sprintf("%d problems found.", n)
	}
	return r
}

var referenceRe = regexp.MustCompile(`(\S+\.go) line (\d+)`)

// judge grades a review against the reference: it must flag the line
// the reference names, or have no findings when the reference says the
// diff is clean.
func judge(prompt string) *provider.Response {
	_, rest, _ := strings.Cut(prompt, "EXPECTED REFERENCE:\n")
	reference, candidate, _ := strings.Cut(rest, "\n\nCANDIDATE ANSWER:\n")
	r, err := parseReview(candidate)
	if err != nil {
		return kit.Reply("0")
	}
	m := referenceRe.FindStringSubmatch(reference)
	if m == nil {
		if len(r.Findings) == 0 {
			return kit.Reply("95")
		}
		return kit.Reply("30")
	}
	for _, f := range r.Findings {
		if f.File == m[1] && fmt.Sprint(f.Line) == m[2] {
			return kit.Reply("90")
		}
	}
	return kit.Reply("20")
}
