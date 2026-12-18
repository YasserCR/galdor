# providers/deepseek

galdor adapter for [DeepSeek's API](https://api-docs.deepseek.com/), over its
native Chat Completions endpoint (`https://api.deepseek.com/chat/completions`).

## Install

```bash
go get github.com/YasserCR/galdor/providers/deepseek
```

Independent Go module: the core galdor module has no DeepSeek
dependencies. The adapter speaks raw HTTP, no third-party SDK.

## Usage

```go
import (
    "context"
    "os"

    "github.com/YasserCR/galdor/pkg/provider"
    "github.com/YasserCR/galdor/pkg/schema"
    "github.com/YasserCR/galdor/providers/deepseek"
)

func main() {
    p, err := deepseek.New(deepseek.Config{APIKey: os.Getenv("DEEPSEEK_API_KEY")})
    if err != nil {
        panic(err)
    }
    resp, err := p.Generate(context.Background(), provider.Request{
        Model:    "deepseek-flash",
        Messages: []schema.Message{schema.UserMessage("What changed in the latest Go release?")},
        ProviderTools: []schema.ProviderTool{
            {Kind: schema.ProviderToolWebSearch},
        },
    })
    if err != nil {
        panic(err)
    }
    println(resp.Message.Text())
}
```

`providerset` builds this adapter for `LLM_PROVIDER=deepseek`.

## What it covers

- `Generate` and `Stream` (SSE) against `/chat/completions`.
- Thinking off unless `Request.Reasoning` enables it. DeepSeek thinks by
  default; the adapter sends `thinking: {"type":"disabled"}` when the
  request does not ask for reasoning. With `Reasoning.Enabled`, the
  model's thinking comes back as thinking parts, and `Reasoning.Effort`
  is sent as `reasoning_effort`.
- Thinking sent back: an assistant message's thinking parts go back as
  `reasoning_content`, which DeepSeek requires on earlier turns when the
  request has tools.
- Web search and URL reading as [provider tools](../../docs/concepts/provider-tools.md):
  `schema.ProviderToolWebSearch` sends `deepseek_web_search`, and
  `schema.ProviderToolWebFetch` sends `deepseek_read_url`. Each web tool
  call comes back as a provider tool call part with its sources or error,
  and goes back unchanged on the next request. Citations come back as the
  text part's `Grounding`, at byte offsets. `Usage.WebSearches` counts the
  searches.
- Function tools together with web search: see [below](#web-search-with-function-tools).
- Tool calls in both directions, and `ToolChoice`. In thinking mode,
  where DeepSeek rejects a forced choice, `ToolChoiceRequired` is sent as
  `auto`.
- Vision: image parts, by URL or as `data:` base64.
- `ResponseFormat`: JSON object output. A JSON schema is sent as JSON
  object output, with the schema in a leading system message; the reply
  is a JSON object, not checked against the schema.
- Prompt cache hits in `Usage.CacheReadTokens`, reasoning tokens in
  `Usage.ReasoningTokens`.
- `Request.Metadata["user_id"]` is sent as `user_id`.
- Errors: 401/403 → `provider.ErrAuth`, 429 → `provider.ErrRateLimited`,
  5xx → `provider.ErrServer`, other 4xx (402 insufficient balance among
  them) → `provider.ErrInvalidRequest`, a context-length message →
  `provider.ErrContextWindow`. A stream that fails after it started ends
  with `provider.ErrServer` and DeepSeek's message.

## Web search with function tools

DeepSeek takes function tools together with `deepseek_web_search` only
in thinking mode, and in testing its model skipped the search about half
the time when a turn also needed a function. So when a request declares
both, the adapter does not send the web search tool. Instead:

- The model gets a `web_search` function next to yours. A function of
  yours with that name is rejected with `provider.ErrInvalidRequest`.
- Each call to it runs as a separate request holding only web search,
  without thinking, and its answer and sources go back to the model,
  which then answers or calls your functions. The reply's thinking stays
  as `Request.Reasoning` asks.
- The reply shows each search as a provider tool call part (the query in
  `Input`) and a result part (the cited pages in `Sources`). Your code
  does not run them; the reply goes back unchanged on the next request,
  as with native search. `ToolCalls` holds only your functions.
- `Usage` adds up the model turns and the searches. Citations come back
  as `Sources`, not as `Grounding` on the answer's text.
- A reply searches in at most 4 turns; past that the model is told to
  answer with what it has.
- `ToolChoiceRequired` is met by a search call, as a provider tool call
  meets it on Anthropic and OpenAI: the turns after a search are not
  forced. `ToolChoiceNone` allows no calls, the `web_search` function's
  included.

URL reading (`deepseek_read_url`) stays a native tool: DeepSeek takes it
together with functions.

## Models

Model availability is DeepSeek's: `deepseek-flash` takes images and runs
the web tools; `deepseek-v4-pro` does neither, and DeepSeek answers a
request that declares them with an error naming the model.

## Testing

Unit tests run without network access against an `httptest` server:

```bash
go test -race ./...
```

Integration tests hit the real API. They are gated behind the
`integration` build tag and the `DEEPSEEK_API_KEY` environment variable:

```bash
export DEEPSEEK_API_KEY=sk-...
go test -tags=integration -race ./...
```

## Notes and gotchas

- `Capabilities().PromptCaching` is **false**: DeepSeek caches prompt
  prefixes on its own, so a request carrying `schema.CacheControl` is
  rejected with `provider.ErrUnsupported`. Cache hits are still reported
  in `Usage.CacheReadTokens`.
- With thinking on, DeepSeek ignores `Temperature`, and
  `deepseek-flash` raises a `TopP` below 0.95 to 0.95.
- The model's thinking is not streamed as deltas: it arrives as a
  thinking part on the terminal `EventMessageStop`, which
  `provider.CollectStream` keeps.
- `Response.ProviderRaw` carries the original JSON body.
