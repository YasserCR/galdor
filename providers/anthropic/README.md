# providers/anthropic

galdor adapter for [Anthropic's Messages API](https://docs.anthropic.com/en/api/messages).

## Install

```bash
go get github.com/YasserCR/galdor/providers/anthropic
```

This is an independent Go module so you only pull it when you actually
use Anthropic. The core galdor module has no Anthropic dependency.

## Usage

```go
import (
    "context"
    "os"

    "github.com/YasserCR/galdor/pkg/provider"
    "github.com/YasserCR/galdor/pkg/schema"
    "github.com/YasserCR/galdor/providers/anthropic"
)

func main() {
    p, err := anthropic.New(anthropic.Config{
        APIKey: os.Getenv("ANTHROPIC_API_KEY"),
    })
    if err != nil {
        panic(err)
    }

    maxTokens := 256
    resp, err := p.Generate(context.Background(), provider.Request{
        Model:     "claude-haiku-4-5",
        MaxTokens: &maxTokens,
        Messages: []schema.Message{
            schema.SystemMessage("Reply briefly."),
            schema.UserMessage("Hello, world!"),
        },
    })
    if err != nil {
        panic(err)
    }
    println(resp.Message.Text())
}
```

## What it covers (Phase 1)

- `Generate` (non-streaming) and `Stream` (SSE) against `/v1/messages`.
- System prompt extraction into Anthropic's dedicated `system` field.
- Tool calls in both directions: `tool_use` in the assistant reply,
  `tool_result` folded onto the trailing user message.
- Vision via `image` content blocks (URL or base64 inline data).
- Prompt caching hints (`schema.EphemeralCache()`) attached to the last
  block of the carrier message.
- Web search, web fetch and code execution as
  [provider tools](../../docs/concepts/provider-tools.md):
  `schema.ProviderToolWebSearch` sends `web_search_20250305`,
  `schema.ProviderToolWebFetch` sends `web_fetch_20250910`, and
  `schema.ProviderToolCodeExecution` sends `code_execution_20250825`;
  set `Native` for another version or for options such as `max_uses`.
  Calls and results come back as provider tool parts and go back
  unchanged; citations come back as the text part's `Grounding`.
  `pause_turn` maps to `schema.StopReasonPauseTurn`, and the reply's
  code-execution container is reused on the next request.
  `Usage.WebSearches` counts the searches.
- Error normalization: 401/403 → `provider.ErrAuth`, 429 →
  `provider.ErrRateLimited` with `RetryAfter`, 5xx → `provider.ErrServer`,
  4xx → `provider.ErrInvalidRequest`. Streaming `event: error` frames
  are surfaced through `StreamReader.Recv`.

## Testing

Unit tests run without network access against an `httptest` server:

```bash
go test -race ./...
```

Integration tests hit the real API. They are gated behind both the
`integration` build tag and the `ANTHROPIC_API_KEY` environment variable
so they never run in CI without explicit credentials.

```bash
export ANTHROPIC_API_KEY=sk-ant-...
go test -tags=integration -race ./...
```

The integration suite uses minimal prompts and exercises the basic
generation path on `claude-haiku-4-5`, `claude-sonnet-4-6`,
`claude-opus-4-7` and `claude-haiku-5-5`, a streaming smoke test on Haiku,
a reasoning + tool loop on Haiku 4.5 (thinking budget) and Haiku 5.5
(adaptive thinking), and structured output on Haiku 4.5 and Sonnet 5.5.
Expected total cost: about one US cent per run.

## Configuration knobs

| Field        | Default                       | Purpose                                  |
|--------------|-------------------------------|------------------------------------------|
| `APIKey`     | —                             | Required.                                |
| `BaseURL`    | `https://api.anthropic.com`   | Override for mocks or gateways.          |
| `APIVersion` | `2023-06-01`                  | Sent as `anthropic-version`.             |
| `HTTPClient` | `&http.Client{Timeout: 60s}`  | Replace for custom transports / proxies. |
| `UserAgent`  | empty                         | Appended to the default `user-agent`.    |

## Notes and gotchas

- `Request.ToolChoice = ToolChoiceRequired` maps to Anthropic's
  `tool_choice.type = "any"`. Claude Opus and Sonnet 5.5 and later, and
  Claude Fable and Mythos 5.1 and later, reject a forced tool choice; on
  those models the request is sent with `"auto"`, so the tool call is the
  model's decision rather than a guarantee. Name the tool in the prompt
  when the call matters.
- `Request.Reasoning` maps per model. Claude 4.6 and later (and any model
  ID the adapter doesn't recognize) get adaptive thinking:
  `Reasoning.Effort` becomes `output_config.effort` (`low` to `max`; not
  every model accepts every level) and the reasoning comes back
  summarized as `thinking` parts. `Reasoning.Budget` is ignored there.
  Claude Haiku 4.5, Opus 4.5 and older models take `Reasoning.Budget` as
  `budget_tokens` (minimum 1024) and ignore `Effort`. Turning reasoning on
  drops `Temperature` and `TopP`.
- Thinking blocks are kept on the response message, signature included,
  even when the model returns them with empty text, and must be sent back
  unchanged on the next turn of a tool loop. Appending the response
  message to the history does that.
- `Request.ResponseFormat` with a JSON schema: on models that reject a
  forced tool choice the schema goes in `output_config.format`, the JSON
  arrives as the reply text, and tools and reasoning can be used in the
  same request. On other models it is sent as a single forced tool, which
  replaces any `Tools` on the request and can't be combined with
  reasoning on Haiku 4.5, Opus 4.5 and older models. `ProviderTools` stay
  declared, so a history that used them is accepted, but the forced call
  keeps them from running in that request.
- `MaxTokens` defaults to 1024 when unset, matching Anthropic's API
  requirement that the field be present.
- `Response.ProviderRaw` carries the original JSON body so trace
  consumers can extract Anthropic-only fields not yet modeled in
  `pkg/schema`.
