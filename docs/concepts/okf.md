# OKF

`memory/okf` reads, searches, writes and validates **Open Knowledge Format** v0.3 bundles: knowledge kept as Markdown files with YAML frontmatter, organized in a git-versioned directory tree. A concept is a `.md` file whose frontmatter has a `type`; links and path fields between concepts form a directed graph. On top of BM25 retrieval the package gives you the rest of the format: provenance, trust tiers, lifecycle and staleness, attested computations, progressive-disclosure indexes, change logs, and a writer that keeps your diffs small.

It lives in its own module (`github.com/YasserCR/galdor/memory/okf`), so it only enters your dependency tree if you use it.

## The one-liner

`Open` reads a bundle from a directory and hands back a ready store:

```go
store, err := okf.Open(ctx, "./knowledge")
if err != nil {
    return err
}
defer store.Close()

hits, _ := store.Retrieve(ctx, memory.Query{Text: "how is MRR defined?", K: 5})
for _, h := range hits {
    fmt.Println(h.Chunk.Metadata[okf.MetaConceptID], h.Chunk.Metadata[okf.MetaTrust], h.Score)
}
```

`Open` is `Load` + `ChunkConcepts` + `NewStore`. Reach for the pieces when you want the documents too — for instance to build a second, vector-backed source and fuse the two:

```go
docs, warnings, err := okf.Load("./knowledge")   // []memory.Document, []string, error
// ... embed docs into a vector store ...
store, _ := okf.NewStore(ctx, okf.ChunkConcepts(docs))
```

`Load` never fails on content. A Markdown file that is not a concept, a malformed field or a broken link comes back in `warnings`, not `err`; only an unreadable bundle root is an error. See [Validating](#validating) for the strict counterpart.

## What counts as a concept

The loader follows the format's discovery rules:

- A `.md` file whose frontmatter has a non-empty `type` is a concept. Its id is its path without `.md`, for example `tables/orders`.
- A `.md` file with no frontmatter or no `type` (a `README.md`, an `AGENTS.md`) is skipped and listed in `Bundle.Skipped`, with a warning.
- `index.md` and `log.md` are never concepts, whatever they contain.
- Any other file is an asset (`Bundle.Assets`): a link or path field may point to it.
- Files and directories whose names start with `.` are not part of the bundle.
- `Load` and `LoadBundle` do not follow symbolic links out of the bundle root.

Frontmatter is parsed as YAML. A block that does not parse, or that repeats a key, makes the file a non-concept.

## The Concept type

`LoadBundle` returns typed concepts. Every frontmatter key the format defines has a field; keys it does not define are kept in `Extensions`, at every level:

```go
bundle, _ := okf.LoadBundle("./knowledge")
c, ok := bundle.Lookup("metrics/revenue")

c.Type, c.Title, c.Description, c.Resource, c.Tags
c.Sources       // []okf.Source: ID, Resource, Title, Author, UsageCount, LastModified, UsageWindow
c.UsageWindow   // *okf.Window: From, To
c.Generated     // *okf.Generated: By, At
c.Verified      // []okf.Verification: By, At
c.Status, c.SupersededBy, c.StaleAfter
c.Runtime, c.Parameters, c.Computation, c.Executor, c.Attester // Attested Computation
c.Extensions    // map[string]any, e.g. "x-acme-owner"
c.Body          // the Markdown after the frontmatter, verbatim
```

String fields hold the value as written; an empty string means the key is absent. Timestamps keep their source form — parse them with `okf.ParseTimestamp`, which accepts an RFC 3339 date-time with an offset or a `YYYY-MM-DD` date (meaning 00:00 UTC), quoted or native YAML.

Values with an unexpected shape never fail a load:

- `null`, `""` and `[]` are absent.
- One item where a list is expected is a list of one, so `verified: { by: …, at: … }` works.
- A scalar `tags: finance, revenue` is the single tag `finance, revenue`; it is never split at commas.
- A `sources`, `verified` or `parameters` entry missing its required key is dropped, with a warning.

### Trust, lifecycle and freshness

```go
c.Trust()           // okf.TrustUnverified | TrustMachineConfirmed | TrustHumanReviewed
c.EffectiveStatus() // "stable" when status is absent, otherwise the value as written
c.Current()         // true for draft and stable; false for deprecated and unknown values
stale, malformed := c.Stale(time.Now())
c.GeneratedAt()     // generated.at, or a legacy timestamp key
```

`Trust` counts only **current** verification events: those whose `at` is at or after `generated.at`. A human review that predates the last rewrite does not make a concept human-reviewed. Only a `human:` actor earns `TrustHumanReviewed`; `team:`, `process:` and agent actors give `TrustMachineConfirmed`. `TrustTier.AtLeast` compares tiers.

`Stale` reports `true` once `now` reaches `stale_after`. A `stale_after` that does not parse reads as stale, with `malformed` set — it is never treated as fresh.

For a deprecated concept, `Bundle.Lookup(id)` plus `c.SupersededBy` (a path) gives you the replacement; the document metadata (`MetaSupersededBy`) already holds it resolved to a concept id.

### Citations

A concept attributes claims with footnotes whose label is a `sources[].id`:

```markdown
The table is sharded daily.[^ga4-schema]

[^ga4-schema]: GA4 BigQuery Export schema
```

`Citations` joins each footnote to its source:

```go
for _, cite := range bundle.Citations("tables/events") {
    if cite.Source == nil {
        fmt.Println(cite.Label, "names no source")
        continue
    }
    fmt.Println(cite.Label, "->", cite.Source.Resource)
}
```

A concept with no sources and no footnotes falls back to a legacy `# Citations` body list (`[1] [title](url)`), returned with `Number`, `Title` and `Target` set. `ParseLegacyCitations` parses such a list from a raw body.

### Attested computations

A concept with `type: Attested Computation` carries a sanctioned way to compute a value: a `runtime`, typed `parameters`, an `executor` and an `attester`. `Computation` locates the computation itself — the file named by the `computation` field, or else the first fenced code block of the body's `Computation` section:

```go
src, ok := bundle.Computation("computations/revenue")
// src.Path: the file (or "" when inline); src.Info: the fence's language; src.Code: the text

if bundle.Attestable("computations/revenue") {
    // runtime, attester and computation are all present
}
```

`Attestable` is a precondition, not a verdict: show a value as attested only after you run the attester on the executor's receipt and it passes. Without a `runtime` or an `attester`, or when the computation is missing, a concept is never attestable.

## Retrieval

`Store` is an ordinary `memory.Store`, so it drops into anything that takes one.

```go
type Store struct {
    // Now returns the time used by FilterFresh. Nil means time.Now.
    Now func() time.Time
}

func NewStore(ctx context.Context, chunks []memory.Chunk) (*Store, error)
func Open(ctx context.Context, root string) (*Store, error)

func (s *Store) Retrieve(ctx context.Context, q memory.Query) ([]memory.Result, error)
func (s *Store) Add(ctx context.Context, chunks []memory.Chunk) error
func (s *Store) Delete(ctx context.Context, documentID string) error
func (s *Store) Close() error
func (s *Store) Len(ctx context.Context) (int, error)
```

Chunking is concept-first: `ChunkConcepts` emits one chunk per concept, splitting on top-level headings only when the body is large, and prefixes each chunk's indexed text with the concept's title, description, tags and resource — so a query matches on what a concept *is*, not only on where a phrase happens to fall. Headings inside code fences do not split a concept.

The BM25 index uses galdor's code-aware tokenizer, which keeps a compound identifier **and** emits its parts: `customer_id` is indexed as `customer_id`, `customer` and `id`. A query for the whole identifier, or for either part, matches — and the concept carrying the literal identifier outranks one that merely mentions the parts.

### Query filters

Beyond `Query.Text` and `Query.K`, the OKF store reads reserved `Query.Filter` keys that the plain key/value contract can't express, and applies them as post-filters:

| Key | Constant | Effect |
|---|---|---|
| `tag` | `okf.FilterTag` | Keep concepts carrying this tag (case-insensitive) |
| `since` | `okf.FilterSince` | Keep concepts generated at or after this timestamp |
| `until` | `okf.FilterUntil` | Keep concepts generated at or before this timestamp |
| `current` | `okf.FilterCurrent` | `"true"`: keep draft and stable concepts |
| `min_trust` | `okf.FilterMinTrust` | Keep concepts at or above a tier: `"machine-confirmed"` or `"human-reviewed"` |
| `fresh` | `okf.FilterFresh` | `"true"`: drop concepts past their `stale_after` |

```go
hits, _ := store.Retrieve(ctx, memory.Query{
    Text: "revenue",
    Filter: map[string]string{
        okf.FilterTag:      "finance",
        okf.FilterSince:    "2026-01-01",
        okf.FilterCurrent:  "true",
        okf.FilterMinTrust: string(okf.TrustHumanReviewed),
    },
})
```

`since` and `until` compare instants, using `generated.at` (or a legacy `timestamp`); a concept with no generation time is dropped whenever either bound is set. A bound that is not a timestamp, or a `min_trust` that is not a tier, makes `Retrieve` return an error.

Every other `Filter` entry is a metadata key pushed down to the index as an exact match — for example `okf.MetaStatus: "deprecated"`, `okf.MetaTrust: "unverified"`, or `okf.MetaSection: "computation"` to keep only chunks from a `schema`, `examples` or `computation` body section.

### Hybrid retrieval

OKF is lexical only. When exact terms and meaning both matter, fuse it with a dense source under the core's `memory.HybridRetriever` — Reciprocal Rank Fusion needs no score calibration between the two:

```go
hybrid := &memory.HybridRetriever{
    Sources: []memory.Searcher{
        &memory.Retriever{Store: okfStore},              // lexical (BM25)
        &memory.Retriever{Store: vecStore, Embedder: emb}, // dense
    },
    K: 8,
}
```

The runnable end-to-end version is [`examples/okf-rag`](../../examples/okf-rag/).

## Tools for agents

Three ReAct-callable tools sit on the bundle: search, browse and read.

```go
search, _ := okf.NewSearchTool(store)   // "okf_search"
browse, _ := okf.NewBrowseTool(bundle)  // "okf_browse"
read, _ := okf.NewReadTool(bundle)      // "okf_read"
registry := tool.NewRegistry(search, browse, read)
```

`okf_search` finds concepts by text:

```go
type SearchInput struct {
    Query       string `json:"query"`             // required
    Type        string `json:"type,omitempty"`
    Tag         string `json:"tag,omitempty"`
    Since       string `json:"since,omitempty"`   // generation time, inclusive
    Until       string `json:"until,omitempty"`
    Section     string `json:"section,omitempty"` // "schema" | "examples" | "computation"
    CurrentOnly bool   `json:"current_only,omitempty"`
    MinTrust    string `json:"min_trust,omitempty"`
    FreshOnly   bool   `json:"fresh_only,omitempty"`
    K           int    `json:"k,omitempty"`
}
```

Each `SearchHit` carries the concept id, title, type, score and a snippet, plus `Status`, `Trust`, `StaleAfter` and `SupersededBy`, so the agent can weigh what it reads and follow a deprecated concept to its replacement. Pass an `*okf.Store` so the OKF-specific filters are honored; any `memory.Store` also works, minus those filters.

`okf_browse` is the complement: given a directory (empty for the root) it returns the directory's index, its subdirectories, and the concepts directly inside it with their type, description and status — so an agent can explore what a bundle holds before searching it.

`okf_read` reads one concept in full, given its id (`{"id": "tables/orders"}`). It returns the body, the type, title and description, the status, trust tier, `stale_after` and replacement, and the concepts it links to (`links`) and is linked from (`linked_from`). A search hit carries only a one-line snippet, so an agent searches or browses to find a concept, then reads it. A trailing `.md` or a leading `/` in the id is accepted. A body over 64 KiB is cut, and `truncated` is set.

## The bundle graph

A `Bundle` holds a directed graph with two kinds of edges: a Markdown link from a concept to a concept, and a path field (`resource`, `sources[].resource`, `computation`, `executor.resource`, `attester.resource`, `superseded_by`) that resolves to a concept. Both relative paths and paths starting with `/` (from the bundle root) resolve; URLs and paths that leave the bundle are external. Reference-style links count; image embeds and `[[wikilinks]]` do not.

```go
bundle.Outlinks("metrics/mrr")        // concepts mrr points to
bundle.Inlinks("metrics/mrr")         // concepts that point to mrr
bundle.Neighborhood("metrics/mrr", 2) // everything reachable within 2 forward hops
c.Links()                             // the same edges, from the concept
```

`GraphExpander` turns that graph into retrieval-time expansion: it wraps a `Store` and, after each `Retrieve`, appends the graph neighbors of the top hits — so "give me this concept and the ones it links to" needs no manual walking.

```go
expander := &okf.GraphExpander{
    Inner:  store,
    Bundle: bundle,
    Depth:  1,   // hops to expand; default 1
    Decay:  0.5, // score multiplier per hop; default 0.5
}
hits, _ := expander.Retrieve(ctx, memory.Query{Text: "MRR"})
```

`GraphExpander` is itself a `memory.Store` (`Add`/`Delete`/`Close` delegate to `Inner`), so it composes. It leaves the wrapped ranking untouched: base hits come first in their original order, then the neighbors, each scored `seed_score × Decay^hops` and never allowed to outrank or duplicate a real hit. Set `IncludeInlinks: true` to expand along reverse edges too.

## Navigating the bundle

A concept id like `references/metrics/mrr` encodes a place in a tree. `Bundle` exposes it:

```go
bundle.Children("references/metrics") // concept ids directly in that dir, sorted
bundle.Dirs("references")             // immediate subdirectories, sorted
bundle.Parent("references/metrics/mrr")
bundle.All                            // every concept, in path order
bundle.Lookup("metrics/mrr")          // (*okf.Concept, bool)
bundle.Documents()                    // every concept as a memory.Document
```

### Indexes and bundle metadata

Each directory may carry an `index.md` — a short "what's here" an agent reads before opening any concept. `IndexFor` returns a directory's real index, or synthesizes one when none exists:

```go
idx := bundle.IndexFor("references/metrics")
if idx.Synthesized {
    // no index.md on disk; this was generated from the directory's children
}
fmt.Println(idx.Title, idx.Body)
```

The bundle-root `index.md` may carry the bundle's metadata in frontmatter: `okf_version`, `title`, `description`, `license` and extension keys. `bundle.Indexes[""]` exposes them as `Version`, `Title`, `Description`, `License` and `Extensions`, and `bundle.Version` repeats the declared version. `Bundle.Logs` holds each directory's `log.md` change history as date-grouped `LogEntry` rows.

### Versions

A bundle that declares a newer or unknown `okf_version` still loads, with a warning. A bundle that declares `0.2` or earlier, or no version, gets the compatibility rules for older bundles: a path field like `tables/orders.md` that does not resolve from its own directory is tried from the bundle root. A `timestamp` key stands in for `generated.at`, and a `# Citations` list for footnoted sources, whenever the newer field is absent.

## Writing

The package writes OKF as well as reads it. `MarshalConcept` renders one concept as Markdown with frontmatter; `WriteBundle` writes a whole `Bundle` — concepts plus each directory's `index.md` and `log.md`:

```go
c, _ := bundle.Lookup("metrics/mrr")
c.Status = okf.StatusDeprecated
c.SupersededBy = "/metrics/mrr_v2.md"
c.Verified = append(c.Verified, okf.Verification{By: "human:ana", At: "2026-12-13T10:00:00Z"})

data, err := okf.MarshalConcept(c) // []byte: frontmatter + body
err = okf.WriteBundle("./knowledge", bundle)
```

For a concept read from a file, `MarshalConcept` keeps the frontmatter text as written and rewrites only the keys whose values changed: comments, spacing, quoting and key order of everything else stay, and an untouched concept comes back byte for byte. Keys you add are appended at the end; extension keys are kept at every level, and deleting one from `Extensions` removes it. A concept built in code gets a fresh block in a fixed key order:

```go
c := &okf.Concept{
    ID:        "metrics/aov",
    Type:      "Metric",
    Title:     "Average order value",
    Tags:      []string{"sales"},
    Generated: &okf.Generated{By: "metrics_agent/2.0", At: "2026-12-13T10:00:00Z"},
    Body:      "# Definition\n\nRevenue divided by orders.\n",
}
data, err := okf.MarshalConcept(c)
```

`MarshalConcept` returns `okf.ErrNoType` for a concept without a type. The root `index.md` keeps its frontmatter the same way when you change `Version`, `License` or another metadata field. `WriteBundle` writes only what a `Bundle` holds: assets and non-concept Markdown files in the target directory are left as they are.

## Validating

The loader never rejects a bundle; `Validate` is the strict check a producer or CI runs before publishing one:

```go
problems := bundle.Validate() // or ValidateAt(now) for a fixed clock
for _, p := range problems {
    fmt.Println(p) // "warning W116 metrics/mrr.md: resource "/nowhere.md" does not resolve ..."
}
if okf.HasErrors(problems) {
    os.Exit(1) // gate the publish
}
```

Each `Problem` has a `Where` (the bundle-relative file, or `"."` for the bundle), a `Line` when the finding has one, a `Severity`, a `Code` and a `Message`. The codes match the reference validator that ships with the specification.

- `SeverityError` is a conformance failure: frontmatter that does not parse as a YAML mapping (`E002`), a repeated key (`E007`), frontmatter in a non-root `index.md` (`E004`) or in a `log.md` (`E006`), and a log date heading that is not `YYYY-MM-DD` (`E005`).
- `SeverityWarning` is a value that does not follow the format: a Markdown file that is not a concept (`W120`), a malformed timestamp or actor, a family entry missing its required key, a path field or link that does not resolve, a footnote with no source, an Attested Computation without `runtime` or without a computation, a missing `okf_version`, and so on.
- `SeverityInfo` needs no fix: a stale concept (`I201`), extension keys without the `x-` prefix (`I203`), verifications that all predate the last change (`I204`), a computation without an attester (`I205`).

`HasErrors` is the gate: warnings and info inform, errors block.

## Metadata keys

Each `memory.Document` and chunk carries the concept's frontmatter, summarized as strings under exported constants:

```go
okf.MetaType         // "type"
okf.MetaTitle        // "title"         (title, or the file name)
okf.MetaDesc         // "description"
okf.MetaTags         // "tags"          (joined with okf.ListSep; split with okf.SplitList)
okf.MetaResource     // "resource"
okf.MetaConceptID    // "concept_id"    (the file's path within the bundle, without .md)
okf.MetaOutlinks     // "outlinks"      (concept ids, joined with okf.ListSep)
okf.MetaGeneratedAt  // "generated_at"
okf.MetaGeneratedBy  // "generated_by"
okf.MetaStatus       // "status"        (effective: "stable" when absent)
okf.MetaTrust        // "trust"         (the trust tier)
okf.MetaStaleAfter   // "stale_after"
okf.MetaSupersededBy // "superseded_by" (a concept id when it names one)
okf.MetaSection      // "section"       (which body section a chunk came from)
okf.MetaExtraPrefix  // "fm."           (prefix for scalar extension keys: "fm.x-acme-owner")
```

## Earlier names

Code written against earlier releases still compiles:

| Earlier name | Use instead |
|---|---|
| `Bundle.Concepts` (`[]memory.Document`) | `Bundle.All` for the typed concepts, `Bundle.Documents()` for this form |
| `Bundle.Concept(id)` (`memory.Document`) | `Bundle.Lookup(id)` |
| `Marshal(doc)` | `MarshalConcept(c)` |
| `MetaTimestamp` | `MetaGeneratedAt` |
| `ParseCitations` | `ParseLegacyCitations`, or `Bundle.Citations` for footnotes |

`LoadBundle` fills `Bundle.Concepts`. `WriteBundle` writes back a document changed or added there, and leaves every other key of the concept as written.

## Gotchas

- **`Load` reads concepts; `LoadBundle` reads everything else.** Typed concepts, the graph, indexes, logs, citations, computations and validation all hang off `*Bundle`.
- **`Open` returns a `Store`, not a `Bundle`.** For `GraphExpander` or the browse tool, load the bundle and build the store from `bundle.Documents()` — they must describe the same bundle.
- **List metadata uses `okf.ListSep`, a newline.** A tag may contain a comma, so split `MetaTags` and `MetaOutlinks` with `okf.SplitList`, not on commas.
- **`GraphExpander.Depth`/`Decay` of 0 mean the default** (1 hop, 0.5 decay), not "no expansion". A `GraphExpander` with a nil `Bundle` simply passes retrieval through.
- **Warnings are not errors.** A bundle with broken links, skipped files or a missing `okf_version` loads and retrieves fine. Check `bundle.Warnings` after loading if you want to surface them, and run `Validate` when you need conformance.
- **The OKF filters need an `*okf.Store`.** Handed a bare `memory.Store`, `NewSearchTool` still works but `tag`, `since`/`until`, `current`, `min_trust` and `fresh` are inert, since only the OKF store applies them.
- **Attestable is not attested.** `Bundle.Attestable` checks that a computation can be attested; only a passing attester run makes a value attested.

## See also

- [memory](memory.md) — the `Store`, `Retriever` and `HybridRetriever` interfaces OKF satisfies.
- [tool](tool.md) — the `Registry` the `okf_search`, `okf_browse` and `okf_read` tools plug into.
- [RAG](../patterns/rag.md) — where OKF fits among the retrieval options.
- [`examples/okf-rag`](../../examples/okf-rag/) — BM25 + hybrid retrieval over an OKF bundle, end to end.
