// Package okf reads, searches, writes and validates Open Knowledge Format
// (OKF) v0.3 bundles: knowledge kept as Markdown files with YAML
// frontmatter in a git-versioned directory tree. A concept is a .md file
// whose frontmatter has a type; links and path fields between concepts form
// a directed graph.
//
// # Reading
//
// LoadBundle reads a bundle into a *Bundle. Its concepts, in All, are
// typed: every frontmatter key the specification defines has a field
// (provenance in Sources, trust in Generated and Verified, lifecycle in
// Status, SupersededBy and StaleAfter, and the Attested Computation
// contract), and keys it does not define are kept in Extensions at every
// level. Values of
// an unexpected shape never fail a load: blank values are absent, one item
// is a list of one, a scalar tag is one tag, and incomplete family entries
// are dropped with a warning. Markdown files that are not concepts are
// listed in Skipped, other files in Assets.
//
// Concept.Trust computes the trust tier from current verification events
// only, Concept.Stale applies stale_after (an unparseable value is never
// fresh), and Concept.Current tells draft and stable concepts from
// deprecated ones. Bundle.Citations joins footnotes to sources,
// Bundle.Computation locates an Attested Computation's code, and
// Bundle.Attestable checks that a value from it may be attested.
//
// Links resolve from the file's directory, or from the bundle root when
// they start with "/"; values outside the root are external and never read.
// Bundles that declare okf_version 0.2 or earlier, or none, also resolve
// bare path fields from the root, and every bundle falls back to the v0.1
// timestamp key and # Citations list when the newer field is absent.
//
// # Retrieval
//
// Load returns the concepts as memory.Documents with their frontmatter
// summarized under the Meta* keys. ChunkConcepts turns them into retrieval
// chunks concept-first, and Store indexes the chunks for BM25 retrieval with
// galdor's code-aware tokenizer. Store applies OKF filters the core
// memory.Query contract cannot express (tags, generation time, current
// status, minimum trust tier, freshness) through reserved Filter keys.
// Open is Load + ChunkConcepts + NewStore. Compose a Store with a dense
// source under memory.HybridRetriever for hybrid search.
//
// Two ReAct-callable tools sit on top: NewSearchTool finds concepts by text
// and reports each hit's status, trust tier and replacement, and
// NewBrowseTool walks the directory tree and its index.md files.
// GraphExpander appends a hit's graph neighbors to retrieval results.
//
// # Writing and validating
//
// MarshalConcept renders a concept as Markdown. For a concept read from a file it
// rewrites only the frontmatter keys whose values changed and leaves every
// other line as written; an untouched concept comes back byte for byte.
// WriteBundle writes a whole Bundle, keeping the bundle-root index.md
// frontmatter. Bundle.Validate is the strict counterpart of the permissive
// loader: it reports conformance errors, warnings and info findings with
// the codes of the reference validator, for a producer or CI to gate on
// with HasErrors.
package okf
