package okf

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/YasserCR/galdor/pkg/memory"
	"github.com/YasserCR/galdor/pkg/memory/bm25"
	"github.com/YasserCR/galdor/pkg/tool"
)

// Reserved Query.Filter keys understood by (*Store).Retrieve. They are
// query-time directives that the core memory.Query contract (exact
// key/value matching) cannot express, so the OKF store applies them as
// post-filters:
//
//   - FilterTag keeps results whose concept carries the tag (tags are a
//     list; the match ignores case).
//   - FilterSince / FilterUntil keep results whose generated.at (or v0.1
//     timestamp) is at or after / at or before the bound. Bounds and values
//     are §5 timestamps, compared as instants. A concept with no parseable
//     generation time is excluded whenever either bound is set.
//   - FilterCurrent ("true") keeps concepts whose status is draft or stable
//     (§5.4).
//   - FilterMinTrust keeps concepts at or above a trust tier (§5.3):
//     "machine-confirmed" or "human-reviewed". Another value is an error.
//   - FilterFresh ("true") drops stale concepts (§5.5), including those
//     whose stale_after does not parse.
//
// Every other Filter entry (MetaType, MetaStatus, MetaTrust, MetaSection,
// ...) is a metadata key pushed down to the underlying store as an exact
// match.
const (
	FilterTag      = "tag"
	FilterSince    = "since"
	FilterUntil    = "until"
	FilterCurrent  = "current"
	FilterMinTrust = "min_trust"
	FilterFresh    = "fresh"
)

var reservedFilters = []string{FilterTag, FilterSince, FilterUntil, FilterCurrent, FilterMinTrust, FilterFresh}

// Store is a memory.Store over an OKF bundle. It is a lexical (BM25)
// backend: it wraps galdor's native BM25 index (memory/bm25), whose
// code-aware tokenizer keeps compound identifiers (customer_id) findable
// both whole and by their parts, and adds OKF-aware filters (tags,
// lifecycle, trust, staleness). Compose it with a vector Retriever under a
// memory.HybridRetriever for hybrid search (see examples/okf-rag).
type Store struct {
	inner *bm25.Store
	// Now returns the time used by FilterFresh. Nil means time.Now.
	Now func() time.Time
}

// NewStore builds an in-memory BM25 store from pre-chunked concepts
// (typically the output of ChunkConcepts). The caller owns Close.
func NewStore(ctx context.Context, chunks []memory.Chunk) (*Store, error) {
	inner := bm25.New()
	if err := inner.Add(ctx, chunks); err != nil {
		_ = inner.Close()
		return nil, err
	}
	return &Store{inner: inner}, nil
}

// Open loads an OKF bundle from a directory and returns a ready BM25 Store.
// It is Load + ChunkConcepts + NewStore; use the pieces directly when you
// also need the documents (e.g. to build a second, vector-backed source
// for hybrid retrieval).
func Open(ctx context.Context, root string) (*Store, error) {
	docs, _, err := Load(root)
	if err != nil {
		return nil, err
	}
	return NewStore(ctx, ChunkConcepts(docs))
}

// Add ingests additional chunks. Add implements memory.Store.
func (s *Store) Add(ctx context.Context, chunks []memory.Chunk) error {
	return s.inner.Add(ctx, chunks)
}

// postFilter holds the reserved filters of one query.
type postFilter struct {
	tag          string
	since, until time.Time
	haveSince    bool
	haveUntil    bool
	current      bool
	minTrust     TrustTier
	fresh        bool
}

func (f postFilter) active() bool {
	return f.tag != "" || f.haveSince || f.haveUntil || f.current || f.minTrust != "" || f.fresh
}

// Retrieve runs a BM25 query. The reserved keys are applied as
// post-filters; every other Filter entry is pushed down to the underlying
// store as an exact metadata match. Retrieve implements memory.Store.
func (s *Store) Retrieve(ctx context.Context, q memory.Query) ([]memory.Result, error) {
	var pf postFilter
	if hasReservedFilter(q.Filter) {
		// Copy the filter without the reserved keys so the caller's map is
		// never mutated and the store sees only real metadata keys.
		rest := make(map[string]string, len(q.Filter))
		for k, v := range q.Filter {
			switch k {
			case FilterTag:
				pf.tag = v
			case FilterSince:
				if t, ok := ParseTimestamp(v); ok {
					pf.since, pf.haveSince = t, true
				} else if v != "" {
					return nil, fmt.Errorf("okf: %s filter %q is not a timestamp", FilterSince, v)
				}
			case FilterUntil:
				if t, ok := ParseTimestamp(v); ok {
					pf.until, pf.haveUntil = t, true
				} else if v != "" {
					return nil, fmt.Errorf("okf: %s filter %q is not a timestamp", FilterUntil, v)
				}
			case FilterCurrent:
				pf.current = v == "true"
			case FilterMinTrust:
				switch tier := TrustTier(v); tier {
				case TrustUnverified, TrustMachineConfirmed, TrustHumanReviewed:
					pf.minTrust = tier
				case "":
				default:
					return nil, fmt.Errorf("okf: %s filter %q is not a trust tier", FilterMinTrust, v)
				}
			case FilterFresh:
				pf.fresh = v == "true"
			default:
				rest[k] = v
			}
		}
		if len(rest) == 0 {
			rest = nil
		}
		q.Filter = rest
	}
	res, err := s.inner.Retrieve(ctx, q)
	if err != nil || !pf.active() {
		return res, err
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	filtered := res[:0]
	for _, r := range res {
		if pf.keep(r.Chunk.Metadata, now) {
			filtered = append(filtered, r)
		}
	}
	return filtered, nil
}

func (f postFilter) keep(meta map[string]string, now time.Time) bool {
	if f.tag != "" && !hasTag(meta[MetaTags], f.tag) {
		return false
	}
	if f.haveSince || f.haveUntil {
		t, ok := ParseTimestamp(meta[MetaGeneratedAt])
		if !ok || (f.haveSince && t.Before(f.since)) || (f.haveUntil && t.After(f.until)) {
			return false
		}
	}
	if f.current {
		if st := meta[MetaStatus]; st != StatusStable && st != StatusDraft {
			return false
		}
	}
	if f.minTrust != "" && !TrustTier(meta[MetaTrust]).AtLeast(f.minTrust) {
		return false
	}
	if f.fresh {
		c := Concept{StaleAfter: meta[MetaStaleAfter]}
		if stale, _ := c.Stale(now); stale {
			return false
		}
	}
	return true
}

// hasReservedFilter reports whether the filter carries any key the OKF
// store handles itself as a post-filter rather than a metadata match.
func hasReservedFilter(filter map[string]string) bool {
	for _, k := range reservedFilters {
		if _, ok := filter[k]; ok {
			return true
		}
	}
	return false
}

// Delete removes every chunk of a concept. Delete implements memory.Store.
func (s *Store) Delete(ctx context.Context, documentID string) error {
	return s.inner.Delete(ctx, documentID)
}

// Close releases the underlying store. Close implements memory.Store.
func (s *Store) Close() error { return s.inner.Close() }

// Len reports the number of indexed chunks. Useful for tests and CLIs.
func (s *Store) Len(ctx context.Context) (int, error) { return s.inner.Len(ctx) }

func hasTag(list, want string) bool {
	for _, t := range SplitList(list) {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

// SearchInput is the argument schema for the tool returned by
// NewSearchTool. Only Query is required.
type SearchInput struct {
	Query string `json:"query"`
	Type  string `json:"type,omitempty"`
	Tag   string `json:"tag,omitempty"`
	// Since / Until bound results by generation time (inclusive), as an
	// RFC 3339 date-time or a YYYY-MM-DD date.
	Since string `json:"since,omitempty"`
	Until string `json:"until,omitempty"`
	// Section keeps only chunks from a conventional body section
	// ("schema", "examples", "computation").
	Section string `json:"section,omitempty"`
	// CurrentOnly drops deprecated concepts and unknown status values.
	CurrentOnly bool `json:"current_only,omitempty"`
	// MinTrust keeps concepts at or above a trust tier:
	// "machine-confirmed" or "human-reviewed".
	MinTrust string `json:"min_trust,omitempty"`
	// FreshOnly drops concepts past their stale_after date.
	FreshOnly bool `json:"fresh_only,omitempty"`
	K         int  `json:"k,omitempty"`
}

// SearchHit is one result row returned by the search tool.
type SearchHit struct {
	ConceptID string  `json:"concept_id"`
	Title     string  `json:"title"`
	Type      string  `json:"type"`
	Score     float32 `json:"score"`
	Snippet   string  `json:"snippet"`
	// Status is the effective status (§5.4).
	Status string `json:"status,omitempty"`
	// Trust is the trust tier (§5.3).
	Trust string `json:"trust,omitempty"`
	// StaleAfter is the date after which the content needs checking.
	StaleAfter string `json:"stale_after,omitempty"`
	// SupersededBy names the concept that replaces a deprecated one.
	SupersededBy string `json:"superseded_by,omitempty"`
}

// SearchOutput is the search tool's result payload.
type SearchOutput struct {
	Hits []SearchHit `json:"hits"`
}

// NewSearchTool wraps a retrieval source as a ReAct-callable tool so an
// agent can query an OKF bundle by text, optionally narrowing by type, tag,
// generation time, section, lifecycle, trust tier or freshness. Pass an
// *okf.Store so the OKF-specific filters are honored. Each hit carries its
// status, trust tier, stale_after and replacement, so the agent can weigh
// what it reads. The dependency points memory/okf → pkg/tool, never the
// reverse.
func NewSearchTool(s memory.Store) (tool.Tool[SearchInput, SearchOutput], error) {
	return tool.NewTool(
		"okf_search",
		"Search the Open Knowledge Format bundle for concepts relevant to a query. "+
			"Optionally filter by concept type (e.g. Metric, \"Warehouse Table\"), tag, "+
			"generation time, current status, minimum trust tier or freshness. "+
			"Each hit reports its status, trust tier and replacement when deprecated.",
		func(ctx context.Context, in SearchInput) (SearchOutput, error) {
			q := memory.Query{Text: in.Query, K: in.K}
			filter := make(map[string]string, 8)
			set := func(k, v string) {
				if v != "" {
					filter[k] = v
				}
			}
			set(MetaType, in.Type)
			set(FilterTag, in.Tag)
			set(FilterSince, in.Since)
			set(FilterUntil, in.Until)
			set(MetaSection, in.Section)
			set(FilterMinTrust, in.MinTrust)
			if in.CurrentOnly {
				filter[FilterCurrent] = "true"
			}
			if in.FreshOnly {
				filter[FilterFresh] = "true"
			}
			if len(filter) > 0 {
				q.Filter = filter
			}
			res, err := s.Retrieve(ctx, q)
			if err != nil {
				return SearchOutput{}, err
			}
			hits := make([]SearchHit, 0, len(res))
			for _, r := range res {
				m := r.Chunk.Metadata
				hits = append(hits, SearchHit{
					ConceptID:    m[MetaConceptID],
					Title:        m[MetaTitle],
					Type:         m[MetaType],
					Score:        r.Score,
					Snippet:      snippet(r.Chunk.Text),
					Status:       m[MetaStatus],
					Trust:        m[MetaTrust],
					StaleAfter:   m[MetaStaleAfter],
					SupersededBy: m[MetaSupersededBy],
				})
			}
			return SearchOutput{Hits: hits}, nil
		},
	)
}

// snippet returns the first substantive line of a chunk (skipping the
// folded header, markdown headings, table rows and fences) for display.
func snippet(text string) string {
	lines := strings.Split(text, "\n")
	// Skip the first line: it is the folded "title. description tags: ..."
	for i, line := range lines {
		if i == 0 {
			continue
		}
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "|") || strings.HasPrefix(s, "```") {
			continue
		}
		if len(s) > 140 {
			return s[:140] + "…"
		}
		return s
	}
	return ""
}
