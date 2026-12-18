# Agent

`pkg/agent` ships high-level agent loops built on top of `pkg/graph`, `pkg/provider` and `pkg/tool`. There are two patterns today: **ReAct** (the canonical `model → tools → model` loop) and **Plan-and-Execute** (a planner LLM emits a multi-step plan, an executor sub-agent runs each step, a replanner decides whether to continue, revise, or finish). Both compile to ordinary `graph.Runnable[S]` values — everything from [Graph](graph.md) applies: streaming, checkpointing, interrupts, hooks.

## The shape

```go
type Config struct {
    Provider      provider.Provider     // required
    Tools         *tool.Registry        // optional
    ProviderTools []schema.ProviderTool // optional: web search, fetch, code the provider runs
    Model         string                // required

    MaxIterations int             // default 10
    Temperature   *float64
    TopP          *float64
    MaxTokens     *int
    StopSequences []string

    ForceToolUse  bool            // ToolChoiceRequired until a tool has run

    InputGuards  []guardrail.InputGuard    // optional: vet input before the model
    OutputGuards []guardrail.OutputGuard   // optional: vet output before returning

    Compact     compact.Compactor          // optional: shorten the conversation before each model call
    TokenBudget int                        // optional: stop once the run has used this many tokens

    NeedsApproval func(schema.ToolCall) bool                                       // optional: calls a person must approve
    Approve       func(context.Context, schema.ToolCall) (agent.Approval, error)  // optional: ask while the run waits

    ClientTools []schema.ToolDef           // optional: tools the caller runs itself
    OnStream    func(provider.Event)       // optional: stream each model call
}

type State struct {
    Messages   []schema.Message
    FinalText  string
    Iterations int

    Usage           schema.Usage              // tokens used by the run's model calls
    StoppedAtBudget bool
    Compactions     int
    Approvals       map[string]agent.Approval // decisions on tool calls, by call ID
}

func (s State) PendingToolCalls() []schema.ToolCall

func NewReAct(cfg Config) (*graph.Runnable[State], error)
func Run(ctx context.Context, cfg Config, input string, system ...string) (string, error)
```

For Plan-and-Execute:

```go
type PlanExecuteConfig struct {
    Provider provider.Provider
    Model    string
    Tools    *tool.Registry
    ProviderTools []schema.ProviderTool // optional: the executor's provider tools

    // Per-role overrides (planner / executor / replanner).
    PlannerProvider, ExecutorProvider, ReplannerProvider provider.Provider
    PlannerModel, ExecutorModel, ReplannerModel          string

    MaxIterations     int   // default 8 plan/exec/replan cycles
    MaxStepIterations int   // default 6 inner ReAct iterations per step

    PlannerPrompt   string  // override the default JSON-emitting prompt
    ReplannerPrompt string
}

type PlanExecuteState struct {
    Input string
    Plan  []string
    Past  []StepRecord
    Final string
    Iter  int
}

func NewPlanAndExecute(cfg PlanExecuteConfig) (*graph.Runnable[PlanExecuteState], error)
func RunPlanAndExecute(ctx context.Context, cfg PlanExecuteConfig, input string) (string, error)
```

## Things you do with it

### 1. One-shot ReAct

`Run` is the convenience wrapper. It builds an initial `State`, invokes a fresh `Runnable`, and returns the final text.

```go
import (
    "github.com/YasserCR/galdor/pkg/agent"
    anthropic "github.com/YasserCR/galdor/providers/anthropic"
)

p, _ := anthropic.New(anthropic.Config{APIKey: os.Getenv("ANTHROPIC_API_KEY")})

answer, err := agent.Run(ctx, agent.Config{
    Provider: p,
    Model:    "claude-haiku-4-5",
}, "What is the capital of Ecuador?", "Be brief.")
```

The last argument is a variadic list of optional system prompts; empty strings are skipped.

### 2. ReAct with tools

Attach a `*tool.Registry`; the agent will pass tool definitions on every model turn and dispatch tool calls automatically.

```go
reg, _ := tool.NewRegistry(weatherTool, builtins.MustNewMathTool())

answer, _ := agent.Run(ctx, agent.Config{
    Provider:      p,
    Tools:         reg,
    Model:         "claude-haiku-4-5",
    MaxIterations: 6,
}, "How's the weather in Quito in Fahrenheit?")
```

`MaxIterations` bounds the number of model↔tools cycles; the loop terminates with the current state if the cap is hit. Default 10. The full runnable example: [`examples/agent-react`](../../examples/agent-react/).

### 3. Build the Runnable yourself

For multi-turn chat, streaming, checkpointing, or interrupts, build the `Runnable` directly:

```go
r, err := agent.NewReAct(agent.Config{
    Provider: p,
    Tools:    reg,
    Model:    "claude-haiku-4-5",
})

initial := agent.State{
    Messages: []schema.Message{
        schema.SystemMessage("You may use tools when helpful."),
        schema.UserMessage("What's the weather in Quito?"),
    },
}
final, err := r.Invoke(ctx, initial)
```

Because `r` is a regular `graph.Runnable[agent.State]`, you can also call `r.Stream`, `r.InvokeWith` with a `Checkpointer`, or `r.Resume` after an `InterruptBefore` (although the ReAct graph itself does not install one — add yours by composing your own graph on top, or use Plan-and-Execute which already has a richer pause story).

### 4. Force tool use

`ForceToolUse: true` sets `provider.ToolChoiceRequired` on the first model turn after each user message, so the model must call at least one tool before being allowed to produce text; once a tool result follows that message, the choice is `auto` and the model can answer. Useful for "always answer through tools" agents. Models that reject a forced tool choice (Claude Opus and Sonnet 5.5 and later, Claude Fable and Mythos 5.1 and later) get `auto` instead, so on them the first tool call is not guaranteed; name the tool in the system prompt.

```go
agent.Config{
    Provider:     p,
    Tools:        reg,
    Model:        "claude-haiku-4-5",
    ForceToolUse: true,
}
```

`Config.validate()` rejects `ForceToolUse: true` without a `Tools` registry — the constraint is meaningless otherwise.

### 5. Plan-and-Execute for multi-step work

When a task needs upfront decomposition (research → analyze → write), `NewPlanAndExecute` compiles a `plan → execute → replan` loop. Each step runs in an inner ReAct sub-agent with the configured tools; the replanner decides after every step whether to continue with the remaining plan, revise it, or finish.

```go
final, err := agent.RunPlanAndExecute(ctx, agent.PlanExecuteConfig{
    Provider: p,
    Model:    "claude-haiku-4-5",
    Tools:    reg,
}, "Research the population of Quito and tell me what fraction of Ecuador's total it represents.")
```

The planner emits JSON, parsed with `parsePlan`; the replanner emits `{"plan": [...], "final": ""}`, parsed with `parseReplan`. Both parsers tolerate leading prose and code fences, but if you override `PlannerPrompt` / `ReplannerPrompt`, keep the JSON contract.

Different roles can use different models — typically a stronger planner and a cheaper executor:

```go
agent.PlanExecuteConfig{
    Provider:        cheap,
    Model:           "claude-haiku-4-5",
    PlannerProvider: strong,
    PlannerModel:    "claude-sonnet-4-5",
    Tools:           reg,
}
```

### 6. Keep long conversations inside the context window

Set `Compact` to shorten the conversation before each model call. [`pkg/compact`](compact.md) provides two compactors: `compact.Window(n)` keeps the system messages and the last `n` messages, and `compact.Summarize` replaces older turns with a model-written summary once the conversation passes a token threshold. The shortened conversation replaces `State.Messages`, and `State.Compactions` counts how often it happened.

```go
summarize, err := compact.Summarize(compact.SummarizeConfig{
    Provider:  p,
    Model:     "claude-haiku-5-5",
    Threshold: 150_000,
})
if err != nil { ... }
answer, err := agent.Run(ctx, agent.Config{Provider: p, Model: "claude-sonnet-5-5", Tools: reg, Compact: summarize}, task)
```

### 7. Cap what a run spends

`State.Usage` totals the tokens the run's model calls reported. Set `TokenBudget` to stop the loop before a model call once the total reaches the budget; `Run` then returns `agent.ErrTokenBudget` together with the last text the model produced. A single call can go past the budget, so leave room for one.

```go
text, err := agent.Run(ctx, agent.Config{Provider: p, Model: m, Tools: reg, TokenBudget: 200_000}, task)
if errors.Is(err, agent.ErrTokenBudget) { ... }
```

### 8. Approve tool calls before they run

`NeedsApproval` picks the tool calls a person must approve. There are two ways to collect the decision.

When a person can answer right away, as in a terminal, set `Approve`. The loop asks it for each selected call and waits. With `Approve` and no `NeedsApproval`, every call is asked about.

```go
agent.Config{
    Provider: p, Model: m, Tools: reg,
    NeedsApproval: func(c schema.ToolCall) bool { return c.Name == "send_email" },
    Approve: func(ctx context.Context, c schema.ToolCall) (agent.Approval, error) {
        ok := askOnTerminal("Run " + c.Name + " with " + string(c.Arguments) + "?")
        return agent.Approval{Approved: ok, Reason: "declined at the terminal"}, nil
    },
}
```

When the answer comes later, from a UI or a chat message, leave `Approve` unset. The run pauses before running tools and returns `graph.ErrInterrupted`. Read the waiting calls with `State.PendingToolCalls`, record a decision for each in `State.Approvals`, keyed by call ID, and continue. With a checkpointer, continue through `Resume` with `OverrideState`. Without one, invoke again with the returned state: the pending calls run without another model call.

```go
r, _ := agent.NewReAct(cfg)
state, err := r.Invoke(ctx, agent.State{Messages: msgs})
if errors.Is(err, graph.ErrInterrupted) {
    state.Approvals = map[string]agent.Approval{}
    for _, c := range state.PendingToolCalls() {
        state.Approvals[c.ID] = agent.Approval{Approved: reviewer.Approves(c)}
    }
    state, err = r.Invoke(ctx, state)
}
```

A denied call does not run. The model receives a tool result that says it was denied, with the reason when there is one.

### 9. Tools the caller runs

`ClientTools` declares tools that the model can call but that run outside the agent, for example in a browser. When the model calls one, the loop first runs its other calls from `Tools`, then stops. The calls left are `State.PendingToolCalls`. Append a `schema.ToolResultMessage` for each and invoke again with the state. `Run` returns `agent.ErrClientToolCalls` in that case. The [AG-UI handler](agui.md) uses this for frontend tools.

### 10. Stream the model's reply

Set `OnStream` to stream each model call, when the provider supports it, and receive every `provider.Event` as it arrives: text deltas, tool-call deltas, start and stop. The reply is assembled from the events afterwards, so `OutputGuards` vet it only after its text has been passed on. With a provider that does not stream, `OnStream` is not called and the loop uses `Generate`.

### 11. Let the provider search the web or run code

`ProviderTools` declares tools the provider runs on its own servers, such as web search. Every model call in the run carries them, next to `Tools`. When the provider pauses a long turn (`schema.StopReasonPauseTurn`), the loop resumes it on its own; each resumption counts toward `MaxIterations` and `TokenBudget`. See [Provider tools](provider-tools.md).

```go
a, err := agent.NewReAct(agent.Config{
    Provider:      p,
    Model:         "claude-haiku-5-5",
    Tools:         registry,
    ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}},
})
```

## From the CLI (`galdor cast`)

You can run a ReAct agent without writing Go: `galdor cast <agent.yaml> "<input>"` maps a YAML *agent block* to `agent.Config` and runs it.

```yaml
version: 1
agent:
  provider: anthropic
  model: claude-haiku-4-5
  system: "Use tools when helpful."
  tools:
    builtins: [math, time]
    mcp:
      - command: [galdor, mcp, serve]   # adopt an MCP server's tools
```

The provider resolves via `providerset` (API key from the environment, never the file); tools come from builtins + MCP servers; custom Go tools stay a library feature. Input can be a positional argument or piped on stdin.

`--trace [--db PATH] [--run-id ID]` records the run — provider, tool and node spans — to the span store, so it shows up in `galdor scry` / `ui` / `weave`:

```bash
galdor cast agent.yaml "What is 6*7?" --trace --db ./traces.db
```

See [`examples/cast-agent`](../../examples/cast-agent/) for a complete file.

## Gotchas

- **Capability-aware validation runs at construction.** If you set `Tools` against a provider whose `Capabilities().ToolCalling` is false, `NewReAct` returns an error immediately — you don't have to wait for the first wire call to fail. Same for `ForceToolUse` without `Tools`.
- **`MaxSteps` is set for you.** The compiled ReAct runnable sets `MaxSteps = MaxIterations*3 + 4` so the graph's hard step ceiling doesn't fire before the soft iteration cap. Override `Runnable.MaxSteps` if you have an unusual topology.
- **`Run` swallows the partial state.** When the underlying `Invoke` returns an error, `Run` returns the last `FinalText` (often empty) and the error. If you need the full conversation on failure, drive the `Runnable` directly and read `state.Messages`.
- **Plan parsing is permissive but not magic.** The default prompts ask for strict JSON; the parsers strip ```json fences and leading prose. If you override the prompts and the LLM emits free text, parsing fails with `agent: planner output: ...`. Keep the JSON contract or replace both prompts together.
- **Tokens spent compacting are not in `State.Usage`.** Count them with `compact.SummarizeConfig.OnUsage`.
- **A paused run must be continued with its state.** After an approval pause, invoking with a fresh conversation starts over. Keep the state the run returned, or use a checkpointer.
- **Inner ReAct iteration caps apply per step.** `MaxStepIterations` (default 6) bounds the inner loop, `MaxIterations` (default 8) bounds the outer plan/execute/replan cycles. Total LLM calls can reach ~`MaxIterations * (1 + MaxStepIterations)`.

## See also

- [Graph](graph.md) — everything you can do to a `*Runnable[S]` works here too.
- [Provider](provider.md) — the `Provider` your agent talks to.
- [Provider tools](provider-tools.md) — web search, fetch and code execution run by the provider.
- [Tool](tool.md) — building and registering tools.
- [Guardrail](guardrail.md) — the guards you can pass via `Config.InputGuards` / `OutputGuards`.
- [Multi-agent pattern](../patterns/multi-agent.md) — when one ReAct is not enough.
- [Human-in-the-loop pattern](../patterns/human-in-the-loop.md) — pausing an agent for review.
- [Compact](compact.md), [Skill](skill.md), [AG-UI](agui.md), [Temporal agent](temporalagent.md) — packages that plug into the loop.
- Examples: [`agent-react`](../../examples/agent-react/), [`tools-loop`](../../examples/tools-loop/), [`integration-support-bot`](../../examples/integration-support-bot/).
