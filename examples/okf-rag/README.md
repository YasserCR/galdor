# okf-rag

Retrieval-augmented generation over an **Open Knowledge Format (OKF)** bundle,
using galdor's BM25 backend (`memory/okf`) with an optional **hybrid** mode that
fuses BM25 with a dense ranking via `memory.HybridRetriever` (Reciprocal Rank
Fusion). No network or API key required.

## Run

```bash
go run ./examples/okf-rag                              # hybrid, default question
go run ./examples/okf-rag --mode bm25 "retention"      # pure lexical
go run ./examples/okf-rag --mode bm25 "mrr_amount"     # exact identifier match
go run ./examples/okf-rag --mode hybrid "how is recurring revenue measured"
```

Flags: `--mode bm25|hybrid` (default `hybrid`), `--k N` (default 3).

## What it shows

1. An embedded OKF v0.3 bundle (`bundle/`, markdown + YAML frontmatter) is
   loaded and chunked **concept-first** by `memory/okf`.
2. **`--mode bm25`** queries the concepts lexically via galdor's native BM25
   index — great for exact identifiers and SQL snippets.
3. **`--mode hybrid`** also embeds the concepts (offline `HashingEmbedder`) into a
   vector store and fuses the BM25 and dense rankings with RRF (k=60).
4. Retrieved concepts are spliced into a scripted provider's system prompt, which
   answers from that context, citing concepts by id.

Each hit also shows its status (`stable`, `draft`, ...) and trust tier
(`human-reviewed`, `machine-confirmed`, `unverified`), computed from the
concept's `status`, `generated` and `verified` frontmatter.

## Making it real

- Swap `memory.NewHashingEmbedder` for a provider-backed embedder
  (`providers/openai.NewEmbedder`, `providers/google.NewEmbedder`) — the dense
  side then contributes true semantic recall (the hashing embedder only captures
  lexical overlap). The wiring is identical.
- Swap the `scriptedProvider` for `anthropic` / `openai` / `google` / `bedrock`.
- Expose the bundle to an agent instead of a prompt: `okf.NewSearchTool(store)`
  returns a ReAct-callable `okf_search` tool, filterable by concept `type`,
  `tag`, generation time, current status, minimum trust tier and freshness.

## Notes

BM25 scores are **corpus-relative**: on this tiny 4-concept bundle a term shared
by most concepts (e.g. "mrr") has near-zero IDF and thus a near-zero score, while
a discriminative term ("retention") scores clearly. The *ranking* is what
matters. The hybrid mode's RRF scores are rank-based and always meaningful.
