package okf

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v3"
)

// Authoring-side validation. The loader never rejects a bundle (§11.2); it
// only records Warnings. Validate is the strict counterpart a producer or
// CI runs before publishing. Errors are conformance failures (§11.1):
// frontmatter that does not parse as a YAML mapping, duplicate keys, and
// reserved files that break §8 or §9. Warnings are values that do not
// follow the rest of the specification, including Markdown files that are
// not concepts (§3.2 asks validators to warn about them). Info findings need
// no fix, for example a concept that is past its stale_after date.
//
// Codes match the reference validator that ships with the specification,
// so a finding can be looked up in either tool.

// Severity classifies a validation Problem.
type Severity string

const (
	// SeverityError marks a conformance failure (§11.1).
	SeverityError Severity = "error"
	// SeverityWarning marks a value that does not follow the specification
	// but leaves the bundle conformant.
	SeverityWarning Severity = "warning"
	// SeverityInfo marks a finding that needs no fix.
	SeverityInfo Severity = "info"
)

// Problem is one finding of Validate.
type Problem struct {
	// Where is the bundle-relative file ("tables/orders.md"), or "." for
	// the bundle as a whole.
	Where string
	// Line is the 1-based line of the finding, or 0 when it concerns the
	// file's frontmatter as a whole.
	Line     int
	Severity Severity
	// Code identifies the rule, for example "E002" or "W120".
	Code    string
	Message string
}

func (p Problem) String() string {
	where := p.Where
	if p.Line > 0 {
		where += ":" + strconv.Itoa(p.Line)
	}
	return string(p.Severity) + " " + p.Code + " " + where + ": " + p.Message
}

// HasErrors reports whether any Problem is an error, for gating a publish
// or CI step.
func HasErrors(ps []Problem) bool {
	for _, p := range ps {
		if p.Severity == SeverityError {
			return true
		}
	}
	return false
}

var spdxRe = regexp.MustCompile(`^[A-Za-z0-9.+-]+( (AND|OR|WITH) [A-Za-z0-9.+-]+)*$`)

// Validate checks the bundle against OKF v0.3 and returns every finding,
// ordered by file. It uses the current time for stale_after checks.
func (b *Bundle) Validate() []Problem { return b.ValidateAt(time.Now()) }

// ValidateAt is Validate with an explicit "now" for stale_after checks.
func (b *Bundle) ValidateAt(now time.Time) []Problem {
	v := &validator{b: b, now: now}
	v.rootIndex()
	for _, dir := range sortedKeys(b.Indexes) {
		if dir != "" && b.Indexes[dir].fm.state != fmAbsent {
			v.add(path.Join(dir, "index.md"), 0, SeverityError, "E004", "an index.md below the bundle root has no frontmatter (section 8)")
		}
	}
	for _, dir := range sortedKeys(b.Logs) {
		v.log(path.Join(dir, "log.md"), b.Logs[dir])
	}
	for _, f := range b.files {
		v.file(f)
	}
	sort.SliceStable(v.ps, func(i, j int) bool {
		if v.ps[i].Where != v.ps[j].Where {
			return v.ps[i].Where < v.ps[j].Where
		}
		return v.ps[i].Line < v.ps[j].Line
	})
	return v.ps
}

type validator struct {
	b   *Bundle
	now time.Time
	ps  []Problem
}

func (v *validator) add(where string, line int, sev Severity, code, msg string) {
	v.ps = append(v.ps, Problem{Where: where, Line: line, Severity: sev, Code: code, Message: msg})
}

func (v *validator) warn(where, code, msg string) { v.add(where, 0, SeverityWarning, code, msg) }

func (v *validator) rootIndex() {
	idx, ok := v.b.Indexes[""]
	if !ok {
		v.warn(".", "W125", `add a bundle-root index.md with okf_version: "`+SpecVersion+`" (section 8.1)`)
		return
	}
	const where = "index.md"
	if !v.frontmatterOK(where, idx.fm) {
		if idx.fm.state == fmAbsent {
			v.warn(where, "W125", `give the root index.md frontmatter with okf_version: "`+SpecVersion+`" (section 8.1)`)
		}
		return
	}
	switch {
	case idx.Version == "":
		v.warn(where, "W125", `add okf_version: "`+SpecVersion+`" to the root index.md (section 8.1)`)
	case idx.versionNotString:
		v.warn(where, "W117", `quote okf_version as a string, for example "`+SpecVersion+`" (section 8.1); found `+idx.Version)
	}
	if lic := idx.License; lic != "" && !spdxRe.MatchString(lic) {
		if _, kind := v.b.ix.resolve(where, lic, true); kind == resolveMissing {
			v.warn(where, "W116", "license "+strconv.Quote(lic)+" is not an SPDX expression or a file in the bundle (section 8.1)")
		}
	}
}

// frontmatterOK reports the two conformance failures any block can have
// and returns whether the block parsed.
func (v *validator) frontmatterOK(where string, fm frontmatter) bool {
	switch fm.state {
	case fmDuplicate:
		v.add(where, fm.dupLine, SeverityError, "E007", "frontmatter repeats the key "+strconv.Quote(fm.dupKey)+"; keys must be unique (section 4)")
	case fmInvalid:
		v.add(where, 0, SeverityError, "E002", "frontmatter does not parse as a YAML mapping: "+fm.problem+" (section 4)")
	}
	return fm.state == fmOK
}

func (v *validator) log(where string, lg Log) {
	if lg.fmPresent {
		v.add(where, 1, SeverityError, "E006", "log.md has no frontmatter (section 9)")
	}
	prev := ""
	for _, h := range lg.headings {
		if !dateRe.MatchString(h.text) {
			v.add(where, h.line, SeverityError, "E005", "a log.md date heading must be YYYY-MM-DD (section 9); found "+strconv.Quote(h.text))
			continue
		}
		if prev != "" && h.text > prev {
			v.add(where, h.line, SeverityWarning, "W118", "log.md puts the newest date first (section 9); "+h.text+" follows "+prev)
		}
		prev = h.text
	}
}

func (v *validator) file(f *mdFile) {
	if f.readErr != nil {
		return
	}
	if !v.frontmatterOK(f.path, f.fm) {
		if f.fm.state == fmAbsent {
			v.warn(f.path, "W120", "not a concept: the file has no frontmatter (section 3.2)")
		}
		return
	}
	if f.concept == nil {
		v.warn(f.path, "W120", "not a concept: the frontmatter has no non-empty type (section 3.2)")
		return
	}
	c, m, where := f.concept, f.fm.node, f.path
	v.ps = append(v.ps, f.decode...)

	for _, key := range []string{"type", "title", "description", "status"} {
		if n := mapGet(m, key); !blank(n) && !isStr(n) {
			v.warn(where, "W117", "quote "+key+": it is not a string (section 4)")
		}
	}
	v.tags(where, mapGet(m, "tags"))
	v.lifecycle(where, c)
	genAt := v.generated(where, c)
	v.verified(where, c, genAt)
	v.sources(where, c)
	if c.StaleAfter != "" || !blank(mapGet(m, "stale_after")) {
		if stale, malformed := c.Stale(v.now); malformed {
			v.warn(where, "W101", "stale_after does not parse, so consumers never treat the concept as fresh (section 5.5); found "+strconv.Quote(c.StaleAfter))
		} else if stale {
			v.add(where, 0, SeverityInfo, "I201", "the concept is stale: stale_after "+c.StaleAfter+" has passed (section 5.5)")
		}
	}
	if c.Resource != "" {
		v.pathField(where, "resource", c.Resource)
	}
	v.body(where, c, f.fm.bodyLine)
	if c.Type == TypeAttestedComputation {
		v.computation(where, c, m)
	}
	var unknown []string
	for k := range c.Extensions {
		if !strings.HasPrefix(k, "x-") {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		v.add(where, 0, SeverityInfo, "I203", "extension keys without the x- prefix: "+strings.Join(unknown, ", ")+" (section 4.1)")
	}
}

func (v *validator) tags(where string, n *yaml.Node) {
	n = deref(n)
	switch {
	case blank(n):
	case n.Kind == yaml.ScalarNode && isStr(n):
		hint := ""
		if strings.Contains(n.Value, ",") {
			hint = "; consumers read it as the single tag " + strconv.Quote(n.Value)
		}
		v.warn(where, "W110", "write tags as a YAML list (sections 4.1 and 11.2)"+hint)
	case n.Kind != yaml.SequenceNode:
		v.warn(where, "W110", "write tags as a YAML list of strings (section 4.1)")
	default:
		for _, item := range n.Content {
			if !isStr(item) {
				v.warn(where, "W110", "write tags as a YAML list of strings (section 4.1)")
				return
			}
		}
	}
}

func (v *validator) lifecycle(where string, c *Concept) {
	switch c.Status {
	case "", StatusDraft, StatusStable, StatusDeprecated:
	default:
		v.warn(where, "W105", "status is draft, stable, or deprecated; consumers treat "+strconv.Quote(c.Status)+" as not current (section 5.4)")
	}
	if c.SupersededBy == "" {
		return
	}
	if c.Status != StatusDeprecated {
		v.warn(where, "W123", "superseded_by has a meaning only with status: deprecated (section 5.4)")
	}
	v.pathField(where, "superseded_by", c.SupersededBy)
}

// generated checks generated and returns its parsed at, if any.
func (v *validator) generated(where string, c *Concept) *time.Time {
	g := c.Generated
	if g == nil {
		return nil
	}
	v.actor(where, "generated.by", g.By)
	if g.At == "" {
		return nil
	}
	t, ok := v.timestamp(where, "generated.at", g.At)
	if ok && isDateOnly(g.At) {
		v.warn(where, "W122", "write generated.at as a date-time, because consumers compare it with verified[].at (section 5)")
	}
	if !ok {
		return nil
	}
	return &t
}

func (v *validator) verified(where string, c *Concept, genAt *time.Time) {
	var times []time.Time
	for i, e := range c.Verified {
		field := "verified[" + itoa(i) + "]"
		v.actor(where, field+".by", e.By)
		t, ok := v.timestamp(where, field+".at", e.At)
		if !ok {
			continue
		}
		times = append(times, t)
		if isDateOnly(e.At) {
			v.warn(where, "W122", "write "+field+".at as a date-time, because consumers compare it with generated.at (section 5)")
		}
	}
	if len(times) == 0 || genAt == nil {
		return
	}
	for _, t := range times {
		if !t.Before(*genAt) {
			return
		}
	}
	v.add(where, 0, SeverityInfo, "I204", "no verification is current: each verified event is older than generated.at, so consumers read the concept as unverified (section 5.3)")
}

func (v *validator) sources(where string, c *Concept) {
	if w := c.UsageWindow; w != nil {
		v.window(where, "usage_window", w)
	}
	ids := make(map[string]bool)
	for i, s := range c.Sources {
		field := "sources[" + itoa(i) + "]"
		if s.ID != "" {
			if ids[s.ID] {
				v.warn(where, "W107", field+".id "+strconv.Quote(s.ID)+" is not unique (section 5.1)")
			}
			ids[s.ID] = true
		}
		if s.Author != "" {
			v.actor(where, field+".author", s.Author)
		}
		if s.LastModified != "" {
			v.timestamp(where, field+".last_modified", s.LastModified)
		}
		if s.UsageWindow != nil {
			v.window(where, field+".usage_window", s.UsageWindow)
		}
		if s.UsageCount != nil && c.UsageWindow == nil && s.UsageWindow == nil {
			v.warn(where, "W109", field+".usage_count needs a usage_window that gives its period (section 5.1)")
		}
		if !strings.ContainsAny(s.Resource, " \t\n") {
			v.pathField(where, field+".resource", s.Resource)
		}
	}
}

func (v *validator) window(where, field string, w *Window) {
	v.timestamp(where, field+".from", w.From)
	v.timestamp(where, field+".to", w.To)
}

func (v *validator) body(where string, c *Concept, bodyLine int) {
	ids := make(map[string]bool, len(c.Sources))
	for _, s := range c.Sources {
		if s.ID != "" {
			ids[s.ID] = true
		}
	}
	for _, r := range footnotes(c.Body) {
		if !ids[r.label] {
			v.add(where, bodyLine+r.line, SeverityWarning, "W108", "footnote [^"+r.label+"] has no sources entry with that id (section 5.1)")
		}
	}
	for _, l := range bodyLinks(c.Body) {
		if _, kind := v.b.ix.resolve(where, l.target, false); kind == resolveMissing {
			v.add(where, bodyLine+l.line, SeverityWarning, "W115", "link target "+strconv.Quote(l.target)+" is not in the bundle (section 6.1)")
		}
	}
}

func (v *validator) computation(where string, c *Concept, m *yaml.Node) {
	if c.Runtime == "" {
		v.warn(where, "W111", "an Attested Computation needs runtime (section 10.2)")
	}
	fences := len(computationBlocks(c.Body))
	switch {
	case c.Computation != "":
		v.pathField(where, "computation", c.Computation)
		if fences > 0 {
			v.warn(where, "W112", "with a computation field, do not also put a fenced block in the Computation section (section 10.3)")
		}
	case fences == 0:
		v.warn(where, "W112", "no computation: no computation field and no fenced block in a Computation section, so the concept is not attestable (section 10.3)")
	case fences > 1:
		v.warn(where, "W126", "put exactly one fenced block in the Computation section; consumers use the first of "+itoa(fences)+" (section 10.3)")
	}
	if c.Executor != nil {
		if r := deref(mapGet(mapGet(m, "executor"), "receipt")); r == nil || r.Kind != yaml.SequenceNode {
			v.warn(where, "W114", "executor.receipt lists the fields that a run returns (section 10.2)")
		}
		v.pathField(where, "executor.resource", c.Executor.Resource)
	}
	if c.Attester != nil {
		v.pathField(where, "attester.resource", c.Attester.Resource)
	} else {
		v.add(where, 0, SeverityInfo, "I205", "without an attester, consumers cannot show values from this computation as attested (section 10.2)")
	}
}

func (v *validator) actor(where, field, value string) {
	if !ValidActor(value) {
		v.warn(where, "W103", field+" is an actor: <producer>/<version> or <scheme>:<id>, such as human:<id> (section 7); found "+strconv.Quote(value))
	}
}

func (v *validator) timestamp(where, field, value string) (time.Time, bool) {
	t, ok := ParseTimestamp(value)
	if !ok {
		v.warn(where, "W101", field+" is an RFC 3339 date-time with an offset, such as 2026-06-30T14:00:00Z, or a date such as 2026-06-30 (section 5); found "+strconv.Quote(value))
	}
	return t, ok
}

func (v *validator) pathField(where, field, value string) {
	switch _, kind := v.b.ix.resolve(where, value, true); kind {
	case resolveMissing:
		v.warn(where, "W116", field+" "+strconv.Quote(value)+" does not resolve to a file in the bundle (section 6.2)")
	case resolveFallback:
		v.warn(where, "W119", field+" "+strconv.Quote(value)+" resolves only from the bundle root, through the v0.2 fallback; write it as /"+value+" (section 6.2)")
	}
}
