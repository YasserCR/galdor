package okf

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// newMapFS builds an in-memory fs.FS from a path→contents map, for bundles
// that would be awkward to keep as testdata files.
func newMapFS(files map[string]string) fs.FS {
	m := make(fstest.MapFS, len(files))
	for p, content := range files {
		m[p] = &fstest.MapFile{Data: []byte(content)}
	}
	return m
}

func loadBundle(t *testing.T) *Bundle {
	t.Helper()
	b, err := LoadBundle(bundlePath())
	if err != nil {
		t.Fatalf("LoadBundle: %v", err)
	}
	return b
}

func loadMap(t *testing.T, files map[string]string) *Bundle {
	t.Helper()
	b, err := LoadBundleFS(newMapFS(files), ".")
	if err != nil {
		t.Fatalf("LoadBundleFS: %v", err)
	}
	return b
}

func TestLoadBundle_ConceptsAndVersion(t *testing.T) {
	b := loadBundle(t)
	if len(b.All) != len(fixtureConcepts) {
		t.Fatalf("len(Concepts) = %d, want %d", len(b.All), len(fixtureConcepts))
	}
	if b.Version != "0.3" {
		t.Fatalf("Version = %q, want 0.3", b.Version)
	}
	if len(b.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", b.Warnings)
	}
}

func TestLoadBundle_RootMetadata(t *testing.T) {
	root := loadBundle(t).Indexes[""]
	if root.Version != "0.3" || root.Title != "Acme subscriptions" || root.License != "CC-BY-4.0" {
		t.Fatalf("root metadata = %q / %q / %q", root.Version, root.Title, root.License)
	}
	if !strings.HasPrefix(root.Description, "Warehouse tables, metrics") {
		t.Fatalf("root description = %q", root.Description)
	}
	if !strings.HasPrefix(root.Body, "# Tables") {
		t.Fatalf("root body starts %q", first80(root.Body))
	}
}

func TestLoadBundle_TypedConcept(t *testing.T) {
	b := loadBundle(t)
	c, ok := b.Lookup("tables/subscriptions")
	if !ok {
		t.Fatal("missing tables/subscriptions")
	}
	if c.Generated == nil || c.Generated.By != "catalog_agent/1.4" || c.Generated.At != "2026-06-02T11:35:00Z" {
		t.Fatalf("Generated = %+v", c.Generated)
	}
	if len(c.Verified) != 1 || c.Verified[0].By != "human:dana" {
		t.Fatalf("Verified = %+v", c.Verified)
	}
	if c.Trust() != TrustHumanReviewed {
		t.Fatalf("Trust = %q", c.Trust())
	}
	if len(c.Sources) != 1 {
		t.Fatalf("Sources = %+v", c.Sources)
	}
	s := c.Sources[0]
	if s.ID != "billing-schema" || s.Author != "team:billing" || s.LastModified != "2026-05-30T00:00:00Z" {
		t.Fatalf("Source = %+v", s)
	}
	// A single verified mapping is a list of one (§5.2).
	comp, _ := b.Lookup("computations/mrr_total")
	if len(comp.Verified) != 1 || comp.Verified[0].By != "human:dana" {
		t.Fatalf("bare verified mapping = %+v", comp.Verified)
	}
	if comp.Runtime != "bigquery" || len(comp.Parameters) != 1 || !comp.Parameters[0].Required {
		t.Fatalf("computation contract = %q %+v", comp.Runtime, comp.Parameters)
	}
	if comp.Executor == nil || len(comp.Executor.Receipt) != 3 || comp.Attester == nil {
		t.Fatalf("executor/attester = %+v / %+v", comp.Executor, comp.Attester)
	}
}

func TestLoadBundle_Indexes(t *testing.T) {
	b := loadBundle(t)
	nested, ok := b.Indexes["references/metrics"]
	if !ok {
		t.Fatalf("missing nested index; keys=%v", sortedKeys(b.Indexes))
	}
	if nested.Title != "metrics" {
		t.Fatalf("nested index Title = %q, want metrics", nested.Title)
	}
	if nested.Synthesized {
		t.Fatal("a real index.md must not be marked Synthesized")
	}
	if !strings.Contains(nested.Body, "MRR") {
		t.Fatalf("nested index Body missing content: %q", nested.Body)
	}
}

func TestLoadBundle_Logs(t *testing.T) {
	b := loadBundle(t)
	lg, ok := b.Logs[""]
	if !ok {
		t.Fatal("missing root log")
	}
	if len(lg.Entries) != 3 {
		t.Fatalf("log entries = %d, want 3: %+v", len(lg.Entries), lg.Entries)
	}
	if lg.Entries[0].Timestamp != "2026-06-04" || lg.Entries[0].Kind != "Update" {
		t.Fatalf("entry[0] = %+v, want 2026-06-04 / Update", lg.Entries[0])
	}
	if !strings.HasPrefix(lg.Entries[0].Text, "Added the MRR metric") {
		t.Fatalf("entry[0] text = %q", lg.Entries[0].Text)
	}
	if lg.Entries[1].Timestamp != "2026-06-04" || lg.Entries[1].Kind != "Creation" {
		t.Fatalf("entry[1] = %+v, want 2026-06-04 / Creation", lg.Entries[1])
	}
	if lg.Entries[2].Timestamp != "2026-06-02" || lg.Entries[2].Kind != "Initialization" {
		t.Fatalf("entry[2] = %+v, want 2026-06-02 / Initialization", lg.Entries[2])
	}
}

func TestParseLog_FlatAndMalformedTolerated(t *testing.T) {
	// A non-conformant log: a flat item with its own timestamp, an undated
	// item, a non-ISO date heading and dates oldest first. The parser keeps
	// every entry; Validate reports the structure problems.
	b := loadMap(t, map[string]string{
		"a.md": "---\ntype: Note\n---\nbody",
		"log.md": "# Log\n\n" +
			"- 2026-06-04T10:00:00Z flat entry with time\n" +
			"- undated entry\n" +
			"## June 5th\n" +
			"* under a bad heading\n" +
			"## 2026-06-01\n* old\n" +
			"## 2026-06-02\n* newer, listed later\n",
	})
	lg := b.Logs[""]
	if len(lg.Entries) != 5 {
		t.Fatalf("entries = %d, want 5: %+v", len(lg.Entries), lg.Entries)
	}
	if lg.Entries[0].Timestamp != "2026-06-04T10:00:00Z" {
		t.Fatalf("flat entry timestamp = %q", lg.Entries[0].Timestamp)
	}
	if lg.Entries[1].Timestamp != "" || lg.Entries[2].Timestamp != "" {
		t.Fatalf("undated entries should have empty timestamps: %+v", lg.Entries)
	}
	ps := b.Validate()
	if !hasCode(ps, "E005") || !hasCode(ps, "W118") {
		t.Fatalf("expected E005 and W118, got %v", ps)
	}
}

func TestBundle_SynthesizeIndex(t *testing.T) {
	b := loadBundle(t)
	idx := b.IndexFor("tables")
	if !idx.Synthesized {
		t.Fatal("IndexFor(tables) should be synthesized")
	}
	if !strings.Contains(idx.Body, "* [Subscriptions](subscriptions.md) - One row per subscription") {
		t.Fatalf("synthesized body not in §8 entry form: %q", idx.Body)
	}
	rootIdx := b.SynthesizeIndex("")
	if !strings.Contains(rootIdx.Body, "* [references](references/)") ||
		!strings.Contains(rootIdx.Body, "* [tables](tables/)") {
		t.Fatalf("root synthesized body missing subdir entries: %q", rootIdx.Body)
	}
	if got := b.IndexFor("references/metrics"); got.Synthesized {
		t.Fatal("IndexFor(references/metrics) should return the real index")
	}
	if got := b.IndexFor("."); got.Synthesized {
		t.Fatal(`IndexFor(".") should resolve to the real root index`)
	}
}

func TestLoadBundle_MissingRootIndexWarns(t *testing.T) {
	// No root index.md: okf_version is unknown, a best-effort warning
	// (§12), never an error.
	b := loadMap(t, map[string]string{"a.md": "---\ntype: Note\n---\nbody"})
	if b.Version != "" {
		t.Fatalf("Version = %q, want empty", b.Version)
	}
	if !hasWarning(b.Warnings, "okf_version unknown") {
		t.Fatalf("expected an okf_version warning, got %v", b.Warnings)
	}
}

func TestLoadBundle_NewerVersionReadBestEffort(t *testing.T) {
	b := loadMap(t, map[string]string{
		"index.md": "---\nokf_version: \"0.9\"\n---\n",
		"a.md":     "---\ntype: Note\n---\nbody",
	})
	if len(b.All) != 1 {
		t.Fatalf("a newer version must still load, got %d concepts", len(b.All))
	}
	if !hasWarning(b.Warnings, "okf_version 0.9") {
		t.Fatalf("expected a version warning, got %v", b.Warnings)
	}
}

func TestLoadBundle_ShapeTolerance(t *testing.T) {
	// §11.2: blank values are absent, one item is a list of one, a scalar
	// tag is one tag (never split at commas), entries missing a required
	// key are dropped with a warning, and unknown keys are kept at every
	// level.
	b := loadMap(t, map[string]string{
		"a.md": "---\n" +
			"type: Note\n" +
			"title: ~\n" +
			"description: \"\"\n" +
			"tags: finance, revenue\n" +
			"sources:\n" +
			"  resource: https://example.com/doc\n" +
			"  x-acme-rank: 3\n" +
			"verified:\n" +
			"  - { by: \"human:ana\" }\n" +
			"  - { by: \"human:ana\", at: \"2026-01-02T00:00:00Z\", x-acme-note: ok }\n" +
			"generated: just a string\n" +
			"status: archived\n" +
			"x-acme-owner: data-team\n" +
			"---\nbody",
	})
	c := b.All[0]
	if c.Title != "" || c.Description != "" {
		t.Fatalf("blank values should read as absent: %q / %q", c.Title, c.Description)
	}
	if len(c.Tags) != 1 || c.Tags[0] != "finance, revenue" {
		t.Fatalf("Tags = %q, want one tag", c.Tags)
	}
	if len(c.Sources) != 1 || c.Sources[0].Extensions["x-acme-rank"] != int64(3) {
		t.Fatalf("Sources = %+v", c.Sources)
	}
	if len(c.Verified) != 1 || c.Verified[0].Extensions["x-acme-note"] != "ok" {
		t.Fatalf("Verified = %+v", c.Verified)
	}
	if c.Generated != nil {
		t.Fatalf("a malformed generated should be ignored, got %+v", c.Generated)
	}
	if c.Extensions["x-acme-owner"] != "data-team" {
		t.Fatalf("Extensions = %+v", c.Extensions)
	}
	// An unknown status is kept as written and is not current (§5.4).
	if c.EffectiveStatus() != "archived" || c.Current() {
		t.Fatalf("status = %q current=%v", c.EffectiveStatus(), c.Current())
	}
	for _, w := range []string{"verified[0] needs by and at", "generated is a mapping with a by field"} {
		if !hasWarning(b.Warnings, w) {
			t.Fatalf("missing warning %q in %v", w, b.Warnings)
		}
	}
	if d := c.Document(); d.Metadata[MetaTags] != "finance, revenue" || d.Metadata[MetaExtraPrefix+"x-acme-owner"] != "data-team" {
		t.Fatalf("metadata = %+v", d.Metadata)
	}
}

func TestLoadBundle_NativeTimestamps(t *testing.T) {
	// Consumers accept quoted and YAML-native timestamps (§5).
	b := loadMap(t, map[string]string{
		"a.md": "---\ntype: Note\ngenerated: { by: a/1, at: 2026-06-20T22:53:05Z }\nstale_after: 2026-09-23\n---\n",
	})
	c := b.All[0]
	if c.Generated.At != "2026-06-20T22:53:05Z" || c.StaleAfter != "2026-09-23" {
		t.Fatalf("timestamps = %q / %q", c.Generated.At, c.StaleAfter)
	}
	if _, ok := ParseTimestamp(c.StaleAfter); !ok {
		t.Fatal("a native date must parse")
	}
}

func TestLoadBundle_LegacyFallbacks(t *testing.T) {
	// A bundle without okf_version reads its v0.1 timestamp and resolves
	// bare path fields from the root (§12.1).
	b := loadMap(t, map[string]string{
		"tables/orders.md": "---\ntype: Table\n---\n",
		"metrics/aov.md": "---\ntype: Metric\ntimestamp: '2026-06-02T11:35:00Z'\n" +
			"resource: tables/orders.md\n---\n# Citations\n\n[1] [Spec](https://example.com/spec)\n",
	})
	aov, _ := b.Lookup("metrics/aov")
	if aov.GeneratedAt() != "2026-06-02T11:35:00Z" {
		t.Fatalf("GeneratedAt = %q, want the v0.1 timestamp", aov.GeneratedAt())
	}
	if out := b.Outlinks("metrics/aov"); len(out) != 1 || out[0] != "tables/orders" {
		t.Fatalf("Outlinks = %v, want the root-resolved resource", out)
	}
	cites := b.Citations("metrics/aov")
	if len(cites) != 1 || cites[0].Number != 1 || cites[0].Target != "https://example.com/spec" {
		t.Fatalf("Citations = %+v", cites)
	}
	// The same bare path in a v0.3 bundle does not resolve from the root.
	b3 := loadMap(t, map[string]string{
		"index.md":         "---\nokf_version: \"0.3\"\n---\n",
		"tables/orders.md": "---\ntype: Table\n---\n",
		"metrics/aov.md":   "---\ntype: Metric\nresource: tables/orders.md\n---\n",
	})
	if out := b3.Outlinks("metrics/aov"); len(out) != 0 {
		t.Fatalf("v0.3 Outlinks = %v, want none", out)
	}
}

func TestLoadBundle_SymlinkOutOfRootNotFollowed(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secret, []byte("---\ntype: Secret\n---\nleaked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("---\ntype: Note\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "link.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	b, err := LoadBundle(dir)
	if err != nil {
		t.Fatalf("LoadBundle: %v", err)
	}
	for _, c := range b.All {
		if c.Type == "Secret" {
			t.Fatal("a symlink out of the bundle root was followed")
		}
	}
}

func hasWarning(warnings []string, sub string) bool {
	for _, w := range warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func hasCode(ps []Problem, code string) bool {
	for _, p := range ps {
		if p.Code == code {
			return true
		}
	}
	return false
}
