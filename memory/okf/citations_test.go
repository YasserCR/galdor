package okf

import "testing"

func TestCitations_Footnotes(t *testing.T) {
	b := loadBundle(t)
	cs := b.Citations("tables/subscriptions")
	if len(cs) != 1 || cs[0].Label != "billing-schema" || cs[0].Source == nil ||
		cs[0].Source.Resource != "https://docs.acme.example/billing/schema" {
		t.Fatalf("Citations = %+v", cs)
	}
	// A footnote with no matching sources entry has no Source.
	b2 := loadMap(t, map[string]string{
		"a.md": "---\ntype: Note\nsources: [{ id: s1, resource: https://e.x/1 }]\n---\nA.[^s1] B.[^nope]\n",
	})
	cs = b2.Citations("a")
	if len(cs) != 2 || cs[0].Source == nil || cs[1].Label != "nope" || cs[1].Source != nil {
		t.Fatalf("Citations = %+v", cs)
	}
	if got := b2.Citations("missing"); got != nil {
		t.Fatalf("Citations(missing) = %v, want nil", got)
	}
}

func TestParseLegacyCitations(t *testing.T) {
	body := "# Overview\n\nprose with a claim.\n\n# Citations\n\n" +
		"[1] [BigQuery announcement](https://cloud.google.com/blog/x)\n" +
		"[2] [Internal runbook](/references/runbook.md)\n" +
		"not a citation line\n"
	cs := ParseLegacyCitations(body)
	if len(cs) != 2 {
		t.Fatalf("citations = %d, want 2: %+v", len(cs), cs)
	}
	if cs[0].Number != 1 || cs[0].Title != "BigQuery announcement" || cs[0].Target != "https://cloud.google.com/blog/x" {
		t.Fatalf("citation[0] = %+v", cs[0])
	}
	if cs[1].Number != 2 || cs[1].Target != "/references/runbook.md" {
		t.Fatalf("citation[1] = %+v", cs[1])
	}
}

func TestComputation_Inline(t *testing.T) {
	b := loadBundle(t)
	cs, ok := b.Computation("computations/mrr_total")
	if !ok {
		t.Fatal("inline computation not found")
	}
	if cs.Path != "" || cs.Info != "sql" || cs.Code[:22] != "SELECT SUM(mrr_amount)" {
		t.Fatalf("computation = %+v", cs)
	}
	if !b.Attestable("computations/mrr_total") {
		t.Fatal("a computation with runtime, attester and code should be attestable")
	}
	if b.Attestable("references/metrics/mrr") {
		t.Fatal("a Metric is not attestable")
	}
}

func TestComputation_LocatorRules(t *testing.T) {
	b := loadMap(t, map[string]string{
		"index.md": "---\nokf_version: \"0.3\"\n---\n",
		// The first fence of a nested Computation section; the section ends
		// at the next heading of the same level.
		"nested.md": "---\ntype: Attested Computation\nruntime: python\nattester: { resource: /a.py }\n---\n" +
			"# Revenue\n\n## Computation\n\n```python\n# a comment\nprint(1)\n```\n\n```python\nprint(2)\n```\n\n## Notes\n\n```\nnot it\n```\n",
		// A computation file takes precedence over the body.
		"file.md":     "---\ntype: Attested Computation\nruntime: sql\ncomputation: lib/rev.sql\nattester: { resource: /a.py }\n---\n",
		"lib/rev.sql": "SELECT 1",
		"a.py":        "def attest(r): return {'ok': True}",
		// No attester: never attestable, even with code.
		"no_attester.md": "---\ntype: Attested Computation\nruntime: sql\n---\n# Computation\n\n```sql\nSELECT 1\n```\n",
		// The computation file does not exist.
		"missing.md": "---\ntype: Attested Computation\nruntime: sql\ncomputation: /nope.sql\nattester: { resource: /a.py }\n---\n",
		// A Computation heading after the fence does not count.
		"after.md": "---\ntype: Attested Computation\nruntime: sql\nattester: { resource: /a.py }\n---\n```sql\nSELECT 1\n```\n# Computation\n",
	})
	if cs, ok := b.Computation("nested"); !ok || cs.Code != "# a comment\nprint(1)" {
		t.Fatalf("nested = %+v %v", cs, ok)
	}
	if cs, ok := b.Computation("file"); !ok || cs.Path != "lib/rev.sql" || cs.Code != "SELECT 1" {
		t.Fatalf("file = %+v %v", cs, ok)
	}
	if !b.Attestable("nested") || !b.Attestable("file") {
		t.Fatal("nested and file should be attestable")
	}
	for _, id := range []string{"no_attester", "missing", "after"} {
		if b.Attestable(id) {
			t.Errorf("%s should not be attestable", id)
		}
	}
}
