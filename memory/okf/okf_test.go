package okf

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/memory"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), bundlePath())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func topConcept(t *testing.T, res []memory.Result) string {
	t.Helper()
	if len(res) == 0 {
		t.Fatal("no results")
	}
	return res[0].Chunk.Metadata[MetaConceptID]
}

func TestStore_RetrieveBM25(t *testing.T) {
	s := openStore(t)
	res, err := s.Retrieve(context.Background(), memory.Query{Text: "monthly recurring revenue", K: 3})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if got := topConcept(t, res); got != "references/metrics/mrr" {
		t.Fatalf("top concept = %q, want references/metrics/mrr", got)
	}
}

func TestStore_TypeFilter(t *testing.T) {
	s := openStore(t)
	// "revenue" also matches the Warehouse Table; the type filter must
	// exclude it, leaving only Metric concepts.
	res, err := s.Retrieve(context.Background(), memory.Query{
		Text:   "revenue",
		K:      5,
		Filter: map[string]string{MetaType: "Metric"},
	})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(res) == 0 {
		t.Fatal("expected at least one Metric hit")
	}
	for _, r := range res {
		if r.Chunk.Metadata[MetaType] != "Metric" {
			t.Fatalf("type filter leaked a %q result", r.Chunk.Metadata[MetaType])
		}
	}
}

func TestStore_TagFilter(t *testing.T) {
	s := openStore(t)
	// "mrr" matches both the mrr metric and the subscriptions table, but
	// only the table carries the `billing` tag.
	res, err := s.Retrieve(context.Background(), memory.Query{
		Text:   "mrr",
		K:      5,
		Filter: map[string]string{FilterTag: "billing"},
	})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("tag filter returned %d results, want 1", len(res))
	}
	if got := res[0].Chunk.Metadata[MetaConceptID]; got != "tables/subscriptions" {
		t.Fatalf("tag-filtered concept = %q, want tables/subscriptions", got)
	}
}

func TestStore_TagFilterDoesNotMutateCallerMap(t *testing.T) {
	s := openStore(t)
	filter := map[string]string{FilterTag: "billing"}
	_, err := s.Retrieve(context.Background(), memory.Query{Text: "mrr", Filter: filter})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if _, ok := filter[FilterTag]; !ok {
		t.Fatal("Retrieve mutated the caller's Filter map")
	}
}

func TestNewSearchTool(t *testing.T) {
	s := openStore(t)
	tl, err := NewSearchTool(s)
	if err != nil {
		t.Fatalf("NewSearchTool: %v", err)
	}
	if tl.Name() != "okf_search" {
		t.Fatalf("tool name = %q", tl.Name())
	}
	out, err := tl.Execute(context.Background(), SearchInput{Query: "monthly recurring revenue", K: 3})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(out.Hits) == 0 {
		t.Fatal("no hits")
	}
	if out.Hits[0].ConceptID != "references/metrics/mrr" {
		t.Fatalf("top hit = %q, want references/metrics/mrr", out.Hits[0].ConceptID)
	}
	if out.Hits[0].Title == "" || out.Hits[0].Snippet == "" {
		t.Fatalf("hit missing title/snippet: %+v", out.Hits[0])
	}

	// Type filter via the tool input.
	out, err = tl.Execute(context.Background(), SearchInput{Query: "revenue", Type: "Metric", K: 5})
	if err != nil {
		t.Fatalf("Execute (typed): %v", err)
	}
	for _, h := range out.Hits {
		if h.Type != "Metric" {
			t.Fatalf("type filter via tool leaked %q", h.Type)
		}
	}
}

// lifecycleStore indexes a small bundle that covers every status, trust
// tier and staleness case, with "ledger" in every body.
func lifecycleStore(t *testing.T) *Store {
	t.Helper()
	b := loadMap(t, map[string]string{
		"index.md": "---\nokf_version: \"0.3\"\n---\n",
		"stable.md": "---\ntype: Note\ngenerated: { by: a/1, at: \"2026-06-01T00:00:00Z\" }\n" +
			"verified: { by: \"human:ana\", at: \"2026-06-02T00:00:00Z\" }\n---\nledger stable",
		"draft.md": "---\ntype: Note\nstatus: draft\n" +
			"verified: { by: \"process:nightly\", at: \"2026-06-02T00:00:00Z\" }\n---\nledger draft",
		"old.md": "---\ntype: Note\nstatus: deprecated\nsuperseded_by: stable.md\n---\nledger old",
		"odd.md": "---\ntype: Note\nstatus: archived\n---\nledger odd",
		// A human review that predates the last change does not count.
		"rewritten.md": "---\ntype: Note\ngenerated: { by: a/1, at: \"2026-06-05T00:00:00Z\" }\n" +
			"verified: { by: \"human:ana\", at: \"2026-06-02T00:00:00Z\" }\n" +
			"stale_after: \"2026-07-01T00:00:00Z\"\n---\nledger rewritten",
		"broken_stale.md": "---\ntype: Note\nstale_after: next quarter\n---\nledger broken",
	})
	s, err := NewStore(context.Background(), ChunkConcepts(b.Documents()))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	s.Now = func() time.Time { return time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func retrieveIDs(t *testing.T, s memory.Store, filter map[string]string) []string {
	t.Helper()
	res, err := s.Retrieve(context.Background(), memory.Query{Text: "ledger", K: 20, Filter: filter})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	ids := make([]string, 0, len(res))
	for _, r := range res {
		ids = append(ids, r.Chunk.Metadata[MetaConceptID])
	}
	slices.Sort(ids)
	return ids
}

func TestStore_LifecycleFilters(t *testing.T) {
	s := lifecycleStore(t)
	cases := []struct {
		name   string
		filter map[string]string
		want   []string
	}{
		{"current", map[string]string{FilterCurrent: "true"}, []string{"broken_stale", "draft", "rewritten", "stable"}},
		{"status", map[string]string{MetaStatus: "deprecated"}, []string{"old"}},
		{"human", map[string]string{FilterMinTrust: string(TrustHumanReviewed)}, []string{"stable"}},
		{"machine", map[string]string{FilterMinTrust: string(TrustMachineConfirmed)}, []string{"draft", "stable"}},
		{"fresh", map[string]string{FilterFresh: "true"}, []string{"draft", "odd", "old", "rewritten", "stable"}},
	}
	for _, c := range cases {
		if got := retrieveIDs(t, s, c.filter); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// Past its stale_after, the rewritten concept is no longer fresh.
	s.Now = func() time.Time { return time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC) }
	if got := retrieveIDs(t, s, map[string]string{FilterFresh: "true"}); slices.Contains(got, "rewritten") {
		t.Fatalf("stale concept kept: %v", got)
	}
}

func TestStore_TagWithCommaIsOneTag(t *testing.T) {
	b := loadMap(t, map[string]string{
		"a.md": "---\ntype: Note\ntags: \"finance, revenue\"\n---\nledger",
	})
	s, err := NewStore(context.Background(), ChunkConcepts(b.Documents()))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if got := retrieveIDs(t, s, map[string]string{FilterTag: "finance"}); len(got) != 0 {
		t.Fatalf("a scalar tag must not split at commas, got %v", got)
	}
	if got := retrieveIDs(t, s, map[string]string{FilterTag: "finance, revenue"}); len(got) != 1 {
		t.Fatalf("the whole tag should match, got %v", got)
	}
}

func TestSearchTool_ReportsLifecycle(t *testing.T) {
	tl, err := NewSearchTool(lifecycleStore(t))
	if err != nil {
		t.Fatalf("NewSearchTool: %v", err)
	}
	out, err := tl.Execute(context.Background(), SearchInput{Query: "ledger old", K: 1})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	h := out.Hits[0]
	if h.ConceptID != "old" || h.Status != StatusDeprecated || h.SupersededBy != "stable" || h.Trust != string(TrustUnverified) {
		t.Fatalf("hit = %+v", h)
	}
	out, err = tl.Execute(context.Background(), SearchInput{Query: "ledger", CurrentOnly: true, MinTrust: string(TrustHumanReviewed), K: 5})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(out.Hits) != 1 || out.Hits[0].ConceptID != "stable" {
		t.Fatalf("filtered hits = %+v", out.Hits)
	}
}
