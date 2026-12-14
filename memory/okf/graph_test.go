package okf

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/YasserCR/galdor/pkg/memory"
)

func TestBundle_OutlinksInlinks(t *testing.T) {
	b := loadBundle(t)

	// Body links come first, in document order: a relative link and a
	// root-relative one (§6.1).
	out := b.Outlinks("references/metrics/mrr")
	if !slices.Equal(out, []string{"tables/subscriptions", "computations/mrr_total"}) {
		t.Fatalf("Outlinks(mrr) = %v", out)
	}
	// A path field that resolves to a concept is an edge too (§6.4): the
	// computation's executor.resource names the run_on_bq playbook. Its
	// attester.resource is an asset, so it is no edge.
	out = b.Outlinks("computations/mrr_total")
	if !slices.Equal(out, []string{"tables/subscriptions", "references/attesters/run_on_bq"}) {
		t.Fatalf("Outlinks(mrr_total) = %v", out)
	}
	in := b.Inlinks("tables/subscriptions")
	if !slices.Equal(in, []string{"computations/mrr_total", "references/metrics/mrr"}) {
		t.Fatalf("Inlinks(subscriptions) = %v", in)
	}
	if in := b.Inlinks("references/metrics/mrr"); len(in) != 0 {
		t.Fatalf("Inlinks(mrr) = %v, want none", in)
	}
	// The resource is a warehouse URI and the source a URL: no edges.
	if out := b.Outlinks("tables/subscriptions"); len(out) != 0 {
		t.Fatalf("Outlinks(subscriptions) = %v, want none", out)
	}
}

func TestBundle_Neighborhood(t *testing.T) {
	b := loadBundle(t)
	if got := b.Neighborhood("references/metrics/mrr", 0); got != nil {
		t.Fatalf("Neighborhood depth 0 = %v, want nil", got)
	}
	got := b.Neighborhood("references/metrics/mrr", 1)
	if !slices.Equal(got, []string{"tables/subscriptions", "computations/mrr_total"}) {
		t.Fatalf("Neighborhood depth 1 = %v", got)
	}
	got = b.Neighborhood("references/metrics/mrr", 2)
	if !slices.Equal(got, []string{"tables/subscriptions", "computations/mrr_total", "references/attesters/run_on_bq"}) {
		t.Fatalf("Neighborhood depth 2 = %v", got)
	}
}

// expanderStore builds an okf.Store over the bundle's concepts.
func expanderStore(t *testing.T, b *Bundle) *Store {
	t.Helper()
	s, err := NewStore(context.Background(), ChunkConcepts(b.Documents()))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestGraphExpander_AppendsForwardNeighbors(t *testing.T) {
	ctx := context.Background()
	b := loadBundle(t)
	exp := &GraphExpander{Inner: expanderStore(t, b), Bundle: b}

	// K=1: the base ranking returns only mrr; the expander then appends its
	// two outlinks, tied on score and ordered by id.
	res, err := exp.Retrieve(ctx, memory.Query{Text: "monthly recurring revenue", K: 1})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	want := []string{"references/metrics/mrr", "computations/mrr_total", "tables/subscriptions"}
	if got := conceptIDs(res); !slices.Equal(got, want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
	// The expanded neighbor must rank below its seed (decayed score).
	if !(res[1].Score < res[0].Score) {
		t.Fatalf("expanded score %v should be < base score %v", res[1].Score, res[0].Score)
	}
}

func TestGraphExpander_NoExpansionWithoutOutlinks(t *testing.T) {
	ctx := context.Background()
	b := loadBundle(t)
	exp := &GraphExpander{Inner: expanderStore(t, b), Bundle: b}

	// subscriptions has no outlinks, so a forward-only expander adds nothing.
	res, err := exp.Retrieve(ctx, memory.Query{Text: "past_due lifecycle state", K: 1})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("len(res) = %d, want 1: %v", len(res), conceptIDs(res))
	}
	if res[0].Chunk.Metadata[MetaConceptID] != "tables/subscriptions" {
		t.Fatalf("hit = %q, want tables/subscriptions", res[0].Chunk.Metadata[MetaConceptID])
	}
}

func TestGraphExpander_IncludeInlinks(t *testing.T) {
	ctx := context.Background()
	b := loadBundle(t)
	exp := &GraphExpander{Inner: expanderStore(t, b), Bundle: b, IncludeInlinks: true}

	// Now a subscriptions hit expands backward to the concepts that link it.
	res, err := exp.Retrieve(ctx, memory.Query{Text: "past_due lifecycle state", K: 1})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	want := []string{"tables/subscriptions", "computations/mrr_total", "references/metrics/mrr"}
	if got := conceptIDs(res); !slices.Equal(got, want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
}

func TestGraphExpander_NoDoubleCount(t *testing.T) {
	ctx := context.Background()
	b := loadBundle(t)
	exp := &GraphExpander{Inner: expanderStore(t, b), Bundle: b}

	// A wide query returns both mrr and subscriptions in the base set; the
	// expander must not append subscriptions a second time.
	res, err := exp.Retrieve(ctx, memory.Query{Text: "recurring revenue subscription", K: 5})
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	seen := map[string]int{}
	for _, r := range res {
		seen[r.Chunk.Metadata[MetaConceptID]]++
	}
	for id, n := range seen {
		if n > 1 {
			t.Fatalf("concept %q appears %d times, want 1", id, n)
		}
	}
}

// TestBundle_ConcurrentLazyBuild hammers the lazily-built indices (graph,
// concept lookup, directory tree) and the expander's chunk index from many
// goroutines at once, so `go test -race` proves the sync.Once guards hold.
func TestBundle_ConcurrentLazyBuild(t *testing.T) {
	b := loadBundle(t)
	exp := &GraphExpander{Inner: expanderStore(t, b), Bundle: b, IncludeInlinks: true}
	ctx := context.Background()

	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			b.Outlinks("references/metrics/mrr")
			b.Inlinks("tables/subscriptions")
			b.Neighborhood("references/metrics/mrr", 2)
			b.Children("references/metrics")
			b.Dirs("")
			b.Lookup("tables/subscriptions")
			_, _ = exp.Retrieve(ctx, memory.Query{Text: "recurring revenue", K: 2})
		})
	}
	wg.Wait()
}

func conceptIDs(res []memory.Result) []string {
	out := make([]string, len(res))
	for i, r := range res {
		out[i] = r.Chunk.Metadata[MetaConceptID]
	}
	return out
}
