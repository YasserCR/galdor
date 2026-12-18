# Provider tools

Provider tools are tools the model's provider runs on its own servers: web search, reading a URL, running code. You declare them on the request; the model decides when to call them, the provider runs them, and the reply comes back with what they did and the answer built from it. Your process never executes them, so they need no `tool.Registry` entry.

They sit next to function tools (`Request.Tools`), which your code runs. A request can carry both.

## Declaring them

```go
resp, err := p.Generate(ctx, provider.Request{
    Model:    "claude-haiku-5-5",
    Messages: []schema.Message{schema.UserMessage("What changed in the latest Go release?")},
    ProviderTools: []schema.ProviderTool{
        {Kind: schema.ProviderToolWebSearch},
    },
})
```

`Kind` names the capability: `schema.ProviderToolWebSearch`, `schema.ProviderToolWebFetch` or `schema.ProviderToolCodeExecution`. Each adapter sends its provider's declaration for that kind.

To use a provider-specific version or option, set `Native` to the provider's own declaration. It is sent as is:

```go
{Kind: schema.ProviderToolWebSearch,
 Native: json.RawMessage(`{"type":"web_search_20250305","name":"web_search","max_uses":3}`)}
```

In an agent, set `agent.Config.ProviderTools`; every model call in the run carries them. `agent.PlanExecuteConfig.ProviderTools` gives them to the executor of each step, and `temporalagent.Input.ProviderTools` to every model call of a durable run.

```go
a, err := agent.NewReAct(agent.Config{
    Provider:      p,
    Model:         "deepseek-flash",
    Tools:         registry,   // your function tools
    ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}},
})
```

## Support

| Adapter | Web search | Web fetch | Code execution |
|---|---|---|---|
| `providers/anthropic` | `web_search_20250305` | `web_fetch_20250910` | `code_execution_20250825` |
| `providers/openai`, `APIResponses` | `web_search` | — | `code_interpreter` (auto container) |
| `providers/google` | `googleSearch` | `urlContext` | `codeExecution` |
| `providers/deepseek` | `deepseek_web_search` | `deepseek_read_url` | — |
| `providers/openai`, Chat Completions | — | — | — |
| `providers/bedrock` | — | — | — |

A kind an adapter has no tool for fails with `provider.ErrUnsupported` before any request is sent. So does any provider tool on an adapter whose `Capabilities().ProviderTools` is false. Whether a given model offers a tool is the provider's call: DeepSeek's web tools run on `deepseek-flash`, not `deepseek-v4-pro`, and the provider answers a model without them with an error.

On Anthropic, newer tool versions (`web_search_20260318` and later) can be passed through `Native` on the models that accept them.

## Reading the reply

What the tools did comes back in `Message.Content`, in the order the provider reported it, as parts of type `schema.ContentTypeProviderToolCall` and `schema.ContentTypeProviderToolResult`. Each carries a `*schema.ProviderToolContent`:

| Field | Holds |
|---|---|
| `ID` | the provider's id for the call; a result shares its call's id |
| `Kind` | the capability, when the adapter recognizes the tool |
| `Name` | the provider's name for the tool |
| `Input` | what the model asked for: the search queries, the URL, the code |
| `Sources` | the pages a search returned or a fetch read |
| `Output` | what code execution printed |
| `Error` | the provider's error code, when the call failed |
| `Container` | the code-execution container the call ran in |

Some providers report a call and its outcome separately (Anthropic, Gemini), others in one item (OpenAI, DeepSeek). Read `Sources`, `Output` and `Error` from whichever part carries them.

`Message.Text()` skips these parts and returns only the answer.

When the answer cites its sources, the text part carries a `*schema.Grounding`. Each `schema.Citation` has the source's `URL` and `Title`, the `CitedText` when the provider quotes it, and `Start`/`End` byte offsets into the part's `Text` (both 0 when the citation covers the whole part):

```go
for _, part := range resp.Message.Content {
    if part.Grounding == nil {
        continue
    }
    for _, c := range part.Grounding.Citations {
        span := part.Text[c.Start:c.End]
        fmt.Printf("%q — %s\n", span, c.URL)
    }
}
```

`Usage.WebSearches` counts the searches the reply ran, on the providers that report it (Anthropic, DeepSeek). OpenAI and Gemini do not report a count, so it stays 0 there.

## Continuing the conversation

Append the whole reply message to the history, as you would any assistant message. The adapter that produced the parts sends them back to the provider in the provider's own format, which keeps the pages read and the code containers available to the next turn. Another adapter leaves them out, so a history can move between providers.

Keep the same `ProviderTools` on every request of a conversation.

## Paused turns

A provider can stop a long turn partway and ask to be resumed: the reply has `StopReason` `schema.StopReasonPauseTurn` and no tool calls. The agent and `temporalagent` resume it on their own (each resumption counts as an iteration). When you call `Generate` yourself, append the reply and send the request again.

## With function tools

A turn can call your function tools and provider tools together; the reply carries the provider tool parts and the `ToolCalls` your code must run. Two providers need special handling for that combination, which the adapter does for you:

- **Gemini** is sent `toolConfig.includeServerSideToolInvocations`, which it requires to mix built-in and function tools. The reply's parts then come in the order Gemini produced them, and go back in that order.
- **DeepSeek** takes function tools together with web search only in thinking mode, and its model often skips the search in that case. The adapter gives the model web search as a function and runs each search as a separate request; the reply shows the searches as provider tool parts, with their cited pages as `Sources`. See the [DeepSeek adapter](../../providers/deepseek/README.md#web-search-with-function-tools).

## Streaming

Text streams as content deltas, as usual. The provider tool parts and the citations arrive with the terminal `EventMessageStop`, whose `Message` holds the reply's full content; `provider.CollectStream` keeps it as the provider ordered it.

## Observability and replay

Provider spans record the reply's web searches as `galdor.usage.web_searches`, and, with content capture on, the request's provider tools as `galdor.request.provider_tools`. Replay fingerprints include the provider tools, so a fixture recorded with them matches only a request that declares the same ones; fixtures recorded without them keep matching.

## Gotchas

- **Code containers expire.** Anthropic keeps a code-execution container for 30 days; OpenAI's expire after 20 minutes idle. A history that refers to an expired container fails on the next request.
- **Provider tools are billed by the provider**, per call or as tokens, on top of the model's tokens.
- **A provider tool cannot be forced.** `ToolChoice` names no provider tool. Whether a provider tool call meets `ToolChoiceRequired` is the provider's rule: on Anthropic, OpenAI and DeepSeek it does, so the reply may search and answer without calling a function; Gemini requires a function call.

## See also

- [Provider](provider.md) — the `Request`, `Response` and `Capabilities` these build on.
- [Agent](agent.md) — `Config.ProviderTools` and how paused turns count as iterations.
- [Replay](replay.md) — fingerprints and fixtures.
