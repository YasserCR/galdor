# Compact

`pkg/compact` shortens a conversation that is outgrowing the model's context window. A `Compactor` takes the running message list and returns a shorter one that keeps what the model needs to carry on. Plug one into `agent.Config.Compact`, or call it yourself before each model call.

## The shape

```go
type Compactor interface {
    Compact(ctx context.Context, msgs []schema.Message) ([]schema.Message, error)
}
type Func func(ctx context.Context, msgs []schema.Message) ([]schema.Message, error)

func Window(n int) Compactor
func Summarize(cfg SummarizeConfig) (Compactor, error)
func Estimate(msgs []schema.Message) int

type SummarizeConfig struct {
    Provider     provider.Provider // required
    Model        string            // required
    Threshold    int               // required: estimated tokens that trigger compaction
    KeepRecent   int               // latest messages kept word for word; default 8
    Instructions string            // replaces the default summarization prompt
    MaxTokens    int               // summary length cap; default 2048
    KeepTools    []string          // tools whose results are kept word for word
    OnUsage      func(schema.Usage)
}

const SummaryPrefix = "[Summary of the earlier conversation]"
```

## Things you do with it

### 1. Keep the latest turns

`Window(n)` keeps every system message and the last `n` other messages. It does not need a model and costs nothing.

```go
agent.Config{Provider: p, Model: m, Tools: reg, Compact: compact.Window(40)}
```

### 2. Summarize older turns

`Summarize` waits until the conversation's estimated size passes `Threshold`. It then asks a model to summarize everything except the system messages and the latest `KeepRecent` messages, and puts the summary in their place. The default instructions keep the user's goal and requirements, decisions, facts still needed from tool results, and the work left to do.

```go
summarize, err := compact.Summarize(compact.SummarizeConfig{
    Provider:  p,
    Model:     "claude-haiku-5-5",
    Threshold: 150_000,
    OnUsage:   func(u schema.Usage) { meter.Add(u) },
})
```

The summary goes into a user message that starts with `SummaryPrefix`. When the kept messages already start with a user message, the summary is added to the front of that message instead, so roles keep alternating for providers that require it.

### 3. Keep some tool results word for word

`KeepTools` names tools whose results must survive compaction exactly, such as skill instructions (`skill.ActivateToolName`). The latest result for each distinct input is copied into the summary message.

### 4. Write your own

Any function can be a compactor:

```go
dropImages := compact.Func(func(_ context.Context, msgs []schema.Message) ([]schema.Message, error) {
    out := make([]schema.Message, len(msgs))
    for i, m := range msgs {
        m.Content = slices.DeleteFunc(slices.Clone(m.Content), func(p schema.ContentPart) bool {
            return p.Type == schema.ContentTypeImage
        })
        out[i] = m
    }
    return out, nil
})
```

Return `msgs` unchanged when there is nothing to do, and do not modify it in place.

## Gotchas

- **The cut never splits a tool call from its results.** Both compactors move the cut earlier when it would start the kept messages with a tool result, so they may keep a few more messages than asked.
- **`Estimate` is rough.** It counts about four characters per token and a flat 1,000 per image. Set `Threshold` with a margin below the model's real window.
- **A failed summary fails the run.** When the summarization call errors or returns empty text, `Compact` returns an error and the agent stops with `agent: compact: ...`.
- **Summarizing costs tokens.** They are not part of `agent.State.Usage`; collect them with `OnUsage`.

## See also

- [Agent](agent.md) — `Config.Compact` and `State.Compactions`.
- [Skill](skill.md) — skills whose instructions should survive compaction.
