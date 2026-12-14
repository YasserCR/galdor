package okf

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/memory"
)

func bundlePath() string { return filepath.Join("testdata", "bundle") }

// fixtureConcepts are the concept ids of testdata/bundle, in path order.
var fixtureConcepts = []string{
	"computations/mrr_total",
	"references/attesters/run_on_bq",
	"references/metrics/churn_rate",
	"references/metrics/mrr",
	"tables/subscriptions",
}

func TestLoad(t *testing.T) {
	docs, warnings, err := Load(bundlePath())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// index.md and log.md are reserved; the .py file is an asset.
	if got := docIDs(docs); !slices.Equal(got, fixtureConcepts) {
		t.Fatalf("ids = %v, want %v", got, fixtureConcepts)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	mrr := findDoc(t, docs, "references/metrics/mrr")
	m := mrr.Metadata
	if m[MetaType] != "Metric" {
		t.Fatalf("mrr type = %q", m[MetaType])
	}
	if got := SplitList(m[MetaTags]); !slices.Equal(got, []string{"metric", "revenue", "recurring", "mrr"}) {
		t.Fatalf("mrr tags = %q", got)
	}
	// A relative link and a root-relative link both resolve (§6).
	if got := SplitList(m[MetaOutlinks]); !slices.Equal(got, []string{"tables/subscriptions", "computations/mrr_total"}) {
		t.Fatalf("mrr outlinks = %q", got)
	}
	if m[MetaGeneratedAt] != "2026-06-04T10:00:00Z" || m[MetaGeneratedBy] != "metrics_agent/2.0" {
		t.Fatalf("generated metadata = %q / %q", m[MetaGeneratedAt], m[MetaGeneratedBy])
	}
	if m[MetaStatus] != StatusStable || m[MetaTrust] != string(TrustMachineConfirmed) {
		t.Fatalf("status/trust = %q / %q", m[MetaStatus], m[MetaTrust])
	}
	if m[MetaStaleAfter] != "2027-06-30T00:00:00Z" {
		t.Fatalf("stale_after = %q", m[MetaStaleAfter])
	}
	// Text is the body without the leading blank line.
	if !strings.HasPrefix(mrr.Text, "# Definition") {
		t.Fatalf("text starts %q", first80(mrr.Text))
	}
}

func TestLoad_ConceptDiscovery(t *testing.T) {
	// §3.2: only .md files with frontmatter and a non-empty type are
	// concepts. Dot-paths are not part of the bundle; other files are
	// assets.
	b, err := LoadBundleFS(newMapFS(map[string]string{
		"index.md":          "---\nokf_version: \"0.3\"\n---\n",
		"README.md":         "# About this bundle\n",
		"AGENTS.md":         "---\ntitle: Agent notes\n---\nno type",
		"empty_type.md":     "---\ntype: \"\"\n---\n",
		"numeric_type.md":   "---\ntype: 42\n---\n",
		"broken.md":         "---\ntype: [unclosed\n---\n",
		"dup.md":            "---\ntype: A\ntype: B\n---\n",
		"unterminated.md":   "---\ntype: Note\n",
		"concept.md":        "---\ntype: Note\n---\nbody",
		"img/diagram.png":   "\x89PNG",
		".hidden/secret.md": "---\ntype: Note\n---\n",
		".draft.md":         "---\ntype: Note\n---\n",
	}), ".")
	if err != nil {
		t.Fatalf("LoadBundleFS: %v", err)
	}
	if len(b.All) != 1 || b.All[0].ID != "concept" {
		t.Fatalf("concepts = %v, want [concept]", bundleIDs(b))
	}
	wantSkipped := []string{"AGENTS.md", "README.md", "broken.md", "dup.md", "empty_type.md", "numeric_type.md", "unterminated.md"}
	if !slices.Equal(b.Skipped, wantSkipped) {
		t.Fatalf("Skipped = %v, want %v", b.Skipped, wantSkipped)
	}
	if !slices.Equal(b.Assets, []string{"img/diagram.png"}) {
		t.Fatalf("Assets = %v", b.Assets)
	}
	if !hasWarning(b.Warnings, "README.md: not a concept: the file has no frontmatter") {
		t.Fatalf("expected a not-a-concept warning, got %v", b.Warnings)
	}
}

func TestChunkConcepts_ShortBodyOneChunk(t *testing.T) {
	docs, _, err := Load(bundlePath())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	chunks := ChunkConcepts(docs)
	if len(chunks) != len(docs) {
		t.Fatalf("len(chunks) = %d, want %d", len(chunks), len(docs))
	}
	mrr := findChunk(t, chunks, "references/metrics/mrr")
	if !strings.HasPrefix(mrr.Text, "MRR (Monthly Recurring Revenue). ") {
		t.Fatalf("chunk text should start with the folded title, got %q", first80(mrr.Text))
	}
	if !strings.Contains(mrr.Text, "tags: metric, revenue, recurring, mrr") {
		t.Fatalf("chunk text should fold tags, got %q", first80(mrr.Text))
	}
}

func TestChunkConcepts_LongBodySplitsByHeading(t *testing.T) {
	long := "para\n\n# First\n" + strings.Repeat("a ", 400) +
		"\n```python\n# a comment, not a heading\n```\n# Second\n" + strings.Repeat("b ", 400)
	doc := memory.Document{
		ID:   "big",
		Text: long,
		Metadata: map[string]string{
			MetaTitle: "Big", MetaDesc: "d", MetaTags: "x", MetaConceptID: "big",
		},
	}
	chunks := ChunkConcepts([]memory.Document{doc})
	ids := make([]string, 0, len(chunks))
	for _, c := range chunks {
		if c.DocumentID != "big" {
			t.Fatalf("chunk DocumentID = %q, want big", c.DocumentID)
		}
		ids = append(ids, c.ID)
	}
	// A "#" line inside a code fence does not start a section.
	if !slices.Equal(ids, []string{"big#body", "big#first", "big#second"}) {
		t.Fatalf("chunk ids = %v", ids)
	}
}

func TestResolve(t *testing.T) {
	ix := &bundleIndex{
		files: map[string]bool{
			"tables/subscriptions.md": true, "tables/my concept.md": true,
			"references/metrics/mrr.md": true, "shared/x.md": true,
		},
		dirs: map[string]bool{"tables": true, "references": true, "references/metrics": true, "shared": true},
	}
	from := "references/metrics/mrr.md"
	cases := []struct {
		value    string
		field    bool
		fallback bool
		want     string
		kind     resolveKind
	}{
		{"../../tables/subscriptions.md", false, false, "tables/subscriptions.md", resolveFound},
		{"/tables/subscriptions.md", false, false, "tables/subscriptions.md", resolveFound},
		{"../../tables/subscriptions.md#columns", false, false, "tables/subscriptions.md", resolveFound},
		{"/tables/my%20concept.md", false, false, "tables/my concept.md", resolveFound},
		{"/tables/", false, false, "tables", resolveFound},
		{"https://example.com/x.md", false, false, "", resolveExternal},
		{"mailto:a@b.c", false, false, "", resolveExternal},
		{"//cdn.example.com/x", false, false, "", resolveExternal},
		{"../../../outside.md", false, false, "", resolveExternal},
		{"/../outside.md", false, false, "", resolveExternal},
		{"missing.md", false, false, "references/metrics/missing.md", resolveMissing},
		// Paths are case-sensitive (§6).
		{"/Tables/subscriptions.md", false, false, "Tables/subscriptions.md", resolveMissing},
		// A bare path field resolves from its directory first; the root
		// fallback applies only to path fields in v0.2-or-earlier bundles.
		{"shared/x.md", true, false, "references/metrics/shared/x.md", resolveMissing},
		{"shared/x.md", true, true, "shared/x.md", resolveFallback},
		{"shared/x.md", false, true, "references/metrics/shared/x.md", resolveMissing},
		{"/missing.md", true, true, "missing.md", resolveMissing},
	}
	for _, c := range cases {
		ix.rootFallback = c.fallback
		got, kind := ix.resolve(from, c.value, c.field)
		if got != c.want || kind != c.kind {
			t.Errorf("resolve(%q, field=%v, fallback=%v) = (%q, %v), want (%q, %v)", c.value, c.field, c.fallback, got, kind, c.want, c.kind)
		}
	}
}

func TestBodyLinks(t *testing.T) {
	body := "See [a](a.md) and ![img](pic.png), [[wiki]], `[code](no.md)`.\n" +
		"    [indented](no.md)\n" +
		"```\n[fenced](no.md)\n```\n" +
		"Ref [b][ref] and [anchor](#top).[^src]\n\n" +
		"[ref]: b.md \"Title\"\n" +
		"[^src]: A footnote, not a link\n"
	links := bodyLinks(body)
	got := make([]string, 0, len(links))
	for _, l := range links {
		got = append(got, l.target)
	}
	if !slices.Equal(got, []string{"a.md", "b.md"}) {
		t.Fatalf("bodyLinks = %v, want [a.md b.md]", got)
	}
	refs := footnotes(body)
	labels := make([]string, 0, len(refs))
	for _, f := range refs {
		labels = append(labels, f.label)
	}
	if !slices.Equal(labels, []string{"src"}) {
		t.Fatalf("footnotes = %v", labels)
	}
}

func docIDs(docs []memory.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}

func bundleIDs(b *Bundle) []string {
	out := make([]string, len(b.All))
	for i, c := range b.All {
		out[i] = c.ID
	}
	return out
}

func findDoc(t *testing.T, docs []memory.Document, id string) memory.Document {
	t.Helper()
	for _, d := range docs {
		if d.ID == id {
			return d
		}
	}
	t.Fatalf("doc %q not found in %v", id, docIDs(docs))
	return memory.Document{}
}

func findChunk(t *testing.T, chunks []memory.Chunk, docID string) memory.Chunk {
	t.Helper()
	for _, c := range chunks {
		if c.DocumentID == docID {
			return c
		}
	}
	t.Fatalf("chunk for %q not found", docID)
	return memory.Chunk{}
}

func first80(s string) string {
	if len(s) > 80 {
		return s[:80]
	}
	return s
}
