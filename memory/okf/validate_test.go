package okf

import (
	"strings"
	"testing"
	"time"
)

var validateNow = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

func TestValidate_CleanFixture(t *testing.T) {
	if ps := loadBundle(t).ValidateAt(validateNow); len(ps) != 0 {
		t.Fatalf("expected a clean bundle, got: %v", ps)
	}
}

func TestValidate_Conformance(t *testing.T) {
	// Errors are §11.1 conformance failures; a .md file without frontmatter
	// or type is only a warning (§3.2).
	b := loadMap(t, map[string]string{
		"index.md":     "---\nokf_version: \"0.3\"\n---\n",
		"README.md":    "# About\n",
		"untyped.md":   "---\ntitle: Notes\n---\n",
		"broken.md":    "---\ntype: [a\n---\n",
		"dup.md":       "---\ntype: A\ntitle: x\ntitle: y\n---\n",
		"sub/index.md": "---\ntitle: Sub\n---\n\n* [A](a.md) - a\n",
		"sub/a.md":     "---\ntype: Note\n---\n",
		"log.md":       "---\nx: 1\n---\n# Log\n## 2026-6-1\n* bad date\n",
	})
	ps := b.ValidateAt(validateNow)
	want := map[string]string{
		"README.md":    "W120",
		"untyped.md":   "W120",
		"broken.md":    "E002",
		"dup.md":       "E007",
		"sub/index.md": "E004",
		"log.md":       "E006",
	}
	for where, code := range want {
		if !hasFinding(ps, where, code) {
			t.Errorf("missing %s on %s; got %v", code, where, ps)
		}
	}
	if !hasFinding(ps, "log.md", "E005") {
		t.Errorf("missing E005; got %v", ps)
	}
	for _, p := range ps {
		if p.Code == "E007" && p.Line != 4 {
			t.Errorf("E007 line = %d, want 4", p.Line)
		}
	}
	if !HasErrors(ps) {
		t.Fatal("HasErrors = false")
	}
	// Non-concepts and bad shapes are never errors.
	clean := loadMap(t, map[string]string{"index.md": "---\nokf_version: \"0.3\"\n---\n", "README.md": "# About\n"})
	if HasErrors(clean.ValidateAt(validateNow)) {
		t.Fatal("a README without frontmatter must not be an error")
	}
}

func TestValidate_FieldShapes(t *testing.T) {
	b := loadMap(t, map[string]string{
		"index.md":  "---\nokf_version: 0.3\nlicense: Not a license\n---\n",
		"target.md": "---\ntype: Note\n---\n",
		"a.md": "---\n" +
			"type: Note\n" +
			"title: 2024\n" +
			"tags: finance, revenue\n" +
			"status: archived\n" +
			"superseded_by: /target.md\n" +
			"generated: { by: not an actor, at: \"2026-06-05\" }\n" +
			"verified:\n" +
			"  - { by: \"human:ana\" }\n" +
			"  - { by: \"human:ana\", at: \"2026-06-01T00:00:00Z\" }\n" +
			"sources:\n" +
			"  - { id: s1, resource: https://e.x/1, usage_count: 5 }\n" +
			"  - { id: s1, resource: https://e.x/2, last_modified: yesterday }\n" +
			"  - { title: no resource }\n" +
			"stale_after: next quarter\n" +
			"resource: /nowhere.md\n" +
			"owner: data-team\n" +
			"x-acme-owner: data-team\n" +
			"---\n" +
			"Claim.[^s1] Other.[^ghost] See [missing](missing.md), [target](target.md) and [site](https://e.x).\n",
	})
	ps := b.ValidateAt(validateNow)
	for _, code := range []string{
		"W117", // okf_version and title not strings
		"W116", // license, resource
		"W110", // tags as a scalar
		"W105", // unknown status
		"W123", // superseded_by without deprecated
		"W103", // actor
		"W122", // date-only generated.at
		"W104", // incomplete verified event
		"W106", // source without resource
		"W107", // duplicate source id
		"W109", // usage_count without window
		"W101", // last_modified and stale_after
		"W108", // footnote without source
		"W115", // broken link
		"I203", // extension key without x-
		"I204", // no current verification
	} {
		if !hasCodeAnywhere(ps, code) {
			t.Errorf("missing %s; got:\n%s", code, joinProblems(ps))
		}
	}
	if HasErrors(ps) {
		t.Fatalf("field-shape findings must not be errors:\n%s", joinProblems(ps))
	}
	for _, p := range ps {
		if p.Code == "W115" && p.Line != 20 {
			t.Errorf("W115 line = %d, want 20", p.Line)
		}
		if p.Code == "I203" && !strings.Contains(p.Message, "owner") {
			t.Errorf("I203 = %q", p.Message)
		}
	}
}

func TestValidate_StaleAndComputation(t *testing.T) {
	b := loadMap(t, map[string]string{
		"index.md": "---\nokf_version: \"0.3\"\n---\n",
		"stale.md": "---\ntype: Note\nstale_after: \"2026-06-01T00:00:00Z\"\n---\n",
		"comp.md": "---\ntype: Attested Computation\nexecutor: { resource: /run.md }\nparameters: [{ name: year }]\n---\n" +
			"# Computation\n\n```sql\nSELECT 1\n```\n\n```sql\nSELECT 2\n```\n",
		"empty.md": "---\ntype: Attested Computation\nruntime: sql\n---\n",
	})
	ps := b.ValidateAt(validateNow)
	checks := []struct{ where, code string }{
		{"stale.md", "I201"},
		{"comp.md", "W111"}, // runtime
		{"comp.md", "W126"}, // two fences
		{"comp.md", "W113"}, // parameter without type
		{"comp.md", "W114"}, // executor without receipt
		{"comp.md", "W116"}, // executor resource missing
		{"comp.md", "I205"}, // no attester
		{"empty.md", "W112"},
	}
	for _, c := range checks {
		if !hasFinding(ps, c.where, c.code) {
			t.Errorf("missing %s on %s; got:\n%s", c.code, c.where, joinProblems(ps))
		}
	}
}

func TestValidate_V02Fallback(t *testing.T) {
	// A bare path field that resolves only from the root works in a v0.2
	// bundle, with a warning to write it as a root path.
	b := loadMap(t, map[string]string{
		"index.md":         "---\nokf_version: \"0.2\"\n---\n",
		"tables/orders.md": "---\ntype: Table\n---\n",
		"metrics/aov.md":   "---\ntype: Metric\nresource: tables/orders.md\n---\n",
	})
	if !hasFinding(b.ValidateAt(validateNow), "metrics/aov.md", "W119") {
		t.Fatal("expected W119 for a root-fallback path")
	}
}

func TestValidate_MissingRootIndex(t *testing.T) {
	b := loadMap(t, map[string]string{"a.md": "---\ntype: Note\n---\n"})
	if !hasFinding(b.ValidateAt(validateNow), ".", "W125") {
		t.Fatal("expected W125 for a bundle without a root index.md")
	}
}

func hasFinding(ps []Problem, where, code string) bool {
	for _, p := range ps {
		if p.Where == where && p.Code == code {
			return true
		}
	}
	return false
}

func hasCodeAnywhere(ps []Problem, code string) bool { return hasCode(ps, code) }

func joinProblems(ps []Problem) string {
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.String())
		b.WriteString("\n")
	}
	return b.String()
}
