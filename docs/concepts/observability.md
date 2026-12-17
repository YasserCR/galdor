# observability

`pkg/observability` is galdor's instrumentation layer. It produces OpenTelemetry spans for every LLM call, tool invocation, and graph node hop, and optionally the matching metrics, following the [GenAI semantic conventions](https://github.com/open-telemetry/semantic-conventions-genai) (v1.45.0): span names, span kinds, `gen_ai.*` attributes and the content format are the ones the conventions define. A small `galdor.*` namespace carries what they don't cover (run id, node name, step counter). The package depends only on the OTel API — export is the caller's choice. galdor ships its own `SQLiteExporter` that feeds the embedded dashboard, but spans drop into Datadog / Honeycomb / Grafana / Tempo just as cleanly.

## Three entry points

```go
func InstrumentProvider(p provider.Provider, tracer trace.Tracer, opts ...InstrumentOption) provider.Provider
func InstrumentTool(t tool.AnyTool, tracer trace.Tracer, opts ...InstrumentOption) tool.AnyTool
func InstrumentRegistry(r *tool.Registry, tracer trace.Tracer, opts ...InstrumentOption) (*tool.Registry, error)
func TraceHooks[S any](tracer trace.Tracer, opts ...TraceOption) graph.Hooks[S]
func AsAgent(name, description string) TraceOption

func WithCaptureContent(enabled bool) InstrumentOption
func WithCaptureReasoning(enabled bool) InstrumentOption
func WithMeter(m metric.Meter) InstrumentOption

func WithRunID(ctx context.Context, runID string) context.Context
func RunIDFromContext(ctx context.Context) string
func WithAgentName(ctx context.Context, name string) context.Context

func DecodeInputMessages(raw string) ([]schema.Message, error)
func DecodeOutputMessages(raw string) ([]schema.Message, error)
func DecodeToolDefinitions(raw string) ([]schema.ToolDef, error)
func OperationOf(name string, attrs map[string]any) string
```

`InstrumentProvider` wraps `Generate` and `Stream`. `InstrumentTool` / `InstrumentRegistry` wrap `ExecuteJSON`. `TraceHooks[S]` returns hooks you drop into `graph.RunOptions[S].Hooks` — one root span per run, one child span per node hop. Provider and tool spans nest under the active node span automatically because hooks plumb the span into `ctx`.

## The `galdor.run.id` contract

The dashboard, `scry` CLI and SQLite store all key on the `galdor.run.id` span attribute to group spans into runs. galdor stamps it for you in three places, in order of precedence:

1. **`WithRunID(ctx, runID)`** — explicit caller-supplied id. Use this when you have a meaningful external id (a BullMQ job id, an A2A task id, a request id).
2. **`TraceHooks[S]` via `graph.RunOptions[S].RunID`** — set automatically on the run / node spans. `BeforeRun` also calls `WithRunID` so any provider or tool span nested inside picks up the same id.
3. **Trace-id fallback** — if neither of the above is set, `InstrumentProvider` and `InstrumentTool` stamp the active trace id. That guarantees instrumented code always lands in *some* run bucket; raw spans produced outside any galdor instrumentation are the only way to end up with an empty run id, and the dashboard banners those as "orphan spans" so the silent-fail mode of older versions is no longer possible.

## Recording the graph topology

The dashboard's run-detail page renders the DAG of the graph that produced the spans, if one is recorded for the run. Wire it in by composing `RecordGraphSpec` with `TraceHooks` via `graph.MergeHooks`:

```go
hooks := graph.MergeHooks(
    observability.TraceHooks[State](tracer),
    observability.RecordGraphSpec[State](exporter, r),
)

final, _ := r.InvokeWith(ctx, state, graph.RunOptions[State]{
    RunID: runID,
    Hooks: hooks,
})
```

`RecordGraphSpec` calls `r.Inspect()` once at construction (topology is fixed after `Compile`) and persists the JSON-encoded spec to the SQLite store on `BeforeRun`. The dashboard's `/runs/{id}` page inlines the spec's rendered SVG above the timeline; runs without a recorded spec hide the panel.

## Wiring it up

```go
import (
    sdktrace "go.opentelemetry.io/otel/sdk/trace"
    "github.com/YasserCR/galdor/pkg/observability"
)

exporter, _ := observability.NewSQLiteExporter("./traces.db")
tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter))
defer tp.Shutdown(ctx)
tracer := tp.Tracer("my-agent")

p = observability.InstrumentProvider(p, tracer,
    observability.WithCaptureContent(true))
reg, _ = observability.InstrumentRegistry(reg, tracer)

final, err := r.InvokeWith(ctx, state, graph.RunOptions[State]{
    RunID: runID,
    Hooks: observability.TraceHooks[State](tracer),
})
```

`WithCaptureContent(true)` records the request messages as `gen_ai.input.messages`, the response as `gen_ai.output.messages` and the tools offered as `gen_ai.tool.definitions`, in the semantic conventions' JSON format, which trace backends render and [replay](replay.md) reads. Passed to `InstrumentTool` or `InstrumentRegistry`, it records each call's `gen_ai.tool.call.arguments` and `gen_ai.tool.call.result`. **Off by default** — prompts routinely contain PII, customer data, or proprietary instructions. Turn it on for local debugging, eval runs, or when you intend to drive replay later.

`WithCaptureReasoning(true)` adds the model's reasoning as `reasoning` parts: to `gen_ai.output.messages` for the response and, together with `WithCaptureContent`, to `gen_ai.input.messages` for the earlier assistant turns a request sends back. On its own, without `WithCaptureContent`, the output message carries only the reasoning. Also off by default: without it, no reasoning is recorded anywhere.

### The content format

Messages follow the conventions' schema: `{"role", "parts", "name"}`, with `text`, `reasoning`, `tool_call`, `tool_call_response`, `uri` and `blob` parts. System messages stay in `gen_ai.input.messages`, in place, with role `system`. The format allows extra properties, and galdor adds the ones it needs to rebuild a request exactly:

| Property | Where | Holds |
|---|---|---|
| `signature` | `reasoning` and `tool_call` parts | the provider's signature, which goes back to the model on the next turn |
| `cache_control` | message | the message's prompt-caching marker |
| `arguments_raw` | `tool_call` part | arguments that are not valid JSON, verbatim |
| `parameters_raw` | tool definition | a schema that is not valid JSON, verbatim |
| `galdor.redacted_reasoning` | part type | redacted reasoning, its data in `signature` |

A tool result is one `tool_call_response` part: `response` is the text, or the list of parts when the result has more than one. `DecodeInputMessages`, `DecodeOutputMessages` and `DecodeToolDefinitions` turn the recorded JSON back into `schema` values.

### Agents

Pass `AsAgent` to `TraceHooks` when the graph is an LLM-driven agent, such as the one `agent.NewReAct` builds. The run span becomes `invoke_agent {name}`, with `gen_ai.agent.name` and `gen_ai.agent.description`, and every provider and tool span inside the run, along with its metrics, carries `gen_ai.agent.name`:

```go
r, _ := agent.NewReAct(cfg)
final, err := r.InvokeWith(ctx, state, graph.RunOptions[agent.State]{
    Hooks: observability.TraceHooks[agent.State](tracer,
        observability.AsAgent("support", "answers billing questions")),
})
```

Without it, the run span is `invoke_workflow`. `WithAgentName(ctx, name)` stamps the agent name on spans started under `ctx` without a graph.

### Metrics

Pass `WithMeter` to record the semantic conventions' client metrics. Without it, no metrics are recorded.

```go
mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
meter := mp.Meter("my-agent")

p = observability.InstrumentProvider(p, tracer, observability.WithMeter(meter))
reg, _ = observability.InstrumentRegistry(reg, tracer, observability.WithMeter(meter))
```

| Metric | Instrument | Unit |
|---|---|---|
| `gen_ai.client.inference.duration` | histogram | `s` |
| `gen_ai.client.inference.time_to_first_chunk` | histogram (streamed calls) | `s` |
| `gen_ai.client.inference.operation.input_tokens` | histogram | `{token}` |
| `gen_ai.client.inference.operation.output_tokens` | histogram | `{token}` |
| `gen_ai.client.inference.usage.input_tokens` | counter | `{token}` |
| `gen_ai.client.inference.usage.output_tokens` | counter | `{token}` |
| `gen_ai.client.inference.usage.cache_read.input_tokens` | counter | `{token}` |
| `gen_ai.client.inference.usage.cache_write.input_tokens` | counter | `{token}` |
| `gen_ai.client.inference.usage.reasoning.output_tokens` | counter | `{token}` |
| `gen_ai.execute_tool.duration` | histogram | `s` |

Inference metrics carry `gen_ai.operation.name`, `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.agent.name` inside an agent run and, on failure, `error.type`; the usage counters add `gen_ai.token.modality` (`text`, or `unknown` when the request carries images). Histograms use the bucket boundaries the conventions recommend.

### Nesting under your own spans

galdor's spans nest under any parent span already in the `context.Context` — standard OTel context propagation, nothing galdor-specific. If your HTTP handler (or job runner) opens a span and passes its ctx into `agent.Run` / `Runnable.Invoke`, every provider, tool and node span galdor emits becomes a child of it, so an agent run appears as a subtree inside your service's existing traces. The reverse also holds: with no ambient span, galdor's spans are roots. Across processes, an A2A call carries the trace to the remote agent: see [Tracing across agents](a2a.md#tracing-across-agents).

## Spans and attributes

| Span | Name | Kind |
|---|---|---|
| Model call (`Generate`, `Stream`) | `chat {gen_ai.request.model}` | CLIENT |
| Tool call | `execute_tool {gen_ai.tool.name}` | INTERNAL |
| Graph run | `invoke_workflow`, or `invoke_agent {gen_ai.agent.name}` with `AsAgent` | INTERNAL |
| Graph node hop | `galdor.graph.node` | INTERNAL |

Node hops are not a GenAI operation, so their span keeps a galdor name and carries no `gen_ai.operation.name`. The keys are constants in `attrs.go`:

```
Model call spans
gen_ai.operation.name                  "chat"
gen_ai.provider.name                   "anthropic", "openai", "gcp.gemini", "aws.bedrock", "groq", ...
gen_ai.request.model                   model ID the request asked for
gen_ai.request.max_tokens              int, when set
gen_ai.request.temperature             float, when set
gen_ai.request.top_p                   float, when set
gen_ai.request.stop_sequences          []string, when set
gen_ai.output.type                     "json" with a response format, "text" otherwise
gen_ai.response.id                     the provider's response ID, when it sends one
gen_ai.response.model                  model that actually served
gen_ai.response.finish_reasons         []string: "stop", "length", "tool_call", "content_filter"
gen_ai.response.time_to_first_chunk    seconds to the first chunk (Stream only)
gen_ai.usage.input_tokens              int
gen_ai.usage.output_tokens             int
gen_ai.usage.cache_read.input_tokens   int, when reported
gen_ai.usage.cache_write.input_tokens  int, when reported
gen_ai.usage.reasoning.output_tokens   int, when reported
gen_ai.agent.name                      inside an agent run
error.type                             on failure: "auth", "rate_limited", "invalid_request",
                                       "context_window_exceeded", "server_error", "timeout",
                                       "canceled", "_OTHER"
gen_ai.input.messages                  JSON (capture-content only)
gen_ai.output.messages                 JSON (capture-content or capture-reasoning)
gen_ai.tool.definitions                JSON (capture-content only)

Tool spans
gen_ai.operation.name                  "execute_tool"
gen_ai.tool.name                       tool invoked
gen_ai.tool.type                       "function"
gen_ai.tool.description                the tool's description
gen_ai.tool.call.id                    the model's call ID, when run through tool.ExecuteCalls
gen_ai.tool.call.arguments             JSON input (capture-content only)
gen_ai.tool.call.result                JSON output (capture-content only)
gen_ai.agent.name                      inside an agent run
error.type                             on failure

Graph run spans
gen_ai.operation.name                  "invoke_workflow" or "invoke_agent"
gen_ai.agent.name                      with AsAgent
gen_ai.agent.description               with AsAgent, when given
error.type                             on failure

galdor.*
galdor.run.id                          user-supplied run ID
galdor.node.name                       graph node name
galdor.step                            step counter inside the run
galdor.state.type                      Go type name of the graph state
galdor.provider.streaming              bool, true for Stream() calls
galdor.response.stop_reason            galdor's stop reason ("end_turn", "tool_use", ...)
galdor.request.tool_choice             the request's tool choice (capture-content only)
galdor.tool.input_size_bytes           int
galdor.tool.output_size_bytes          int
```

To pick out spans by kind of work, filter on `gen_ai.operation.name`, not the span name: the name carries the model or tool. `OperationOf(name, attrs)` does that for stored spans, and also recognizes the spans earlier galdor versions recorded (`galdor.provider.generate`, `galdor.provider.stream`, `galdor.tool.execute`, `galdor.graph.run`), so the dashboard, `scry` and replay keep reading older runs.

A tool that runs through `tool.ExecuteCalls` (as the ReAct agent's tools do) can read the model's call ID with `tool.CallIDFromContext(ctx)`.

## The embedded SQLite store

`NewSQLiteExporter(path)` opens (or creates) a galdor-managed SQLite database via `internal/store` and registers as an `sdktrace.SpanExporter`. The schema is intentionally small — one denormalized spans table with run id and JSON-encoded attribute blobs — because everything richer is a SQL query, not a schema problem. Users don't touch `internal/store` directly; the `galdor scry` CLI and the embedded dashboard both read from it. `Exporter.Store()` exposes the underlying store if you need to query it from your own code.

The store opens SQLite in `journal_mode=WAL` for write concurrency. The exporter runs `PRAGMA wal_checkpoint(PASSIVE)` every 3 s in a background goroutine so the `.db-wal` sidecar folds back into the main file without waiting for the autocheckpoint threshold. `Shutdown` runs a final `wal_checkpoint(TRUNCATE)` so deploy artifacts ship a 0-byte WAL. Pass `WithCheckpointInterval(d)` to tune the cadence, `WithCheckpointInterval(0)` to disable when you run an external checkpointer.

## The `galdor scry` CLI

`scry` (Old English: *to perceive*) is the introspection family. Every command honors `--db`, `$GALDOR_DB`, and `~/.galdor/traces.db` in that order.

```
galdor scry list   [--db PATH] [--limit N] [--format text|json]
galdor scry show   <run-id> [--db PATH] [--format tree|json]
galdor scry stats  [--db PATH] [--by overall|provider|model] [--format text|json]
galdor scry tail   [--db PATH] [--interval DURATION] [--format text|json]
galdor scry replay <run-id> [--db PATH] [-o FILE] [--note TEXT]
```

`list` prints a runs table (id, status, duration, span count, errors). `show` renders the per-run span tree with node names, provider, token usage, and tool names extracted from attributes. `stats` aggregates token counts and durations. `tail` polls for new runs. `replay` is covered in [replay](replay.md).

## The dashboard

`galdor ui --db ./traces.db` starts the embedded server. The default bind is `127.0.0.1:7777` — use `--addr 0.0.0.0:7777` to opt into LAN exposure deliberately. The handler lives in `internal/ui` and serves:

```
GET  /                           run list
GET  /runs/{runID}               span tree
GET  /runs/{runID}/steps         step-by-step time-travel view
GET  /runs/{runID}/spans/{id}    single span detail
GET  /api/runs                   JSON run list
GET  /api/runs/{runID}/spans     JSON span list
GET  /api/stream/runs            SSE live feed of new runs
GET  /graph                      graph viewer page
POST /api/graph/svg              render a graph.Graph as SVG
```

Templates and CSS are compiled into the binary via `embed.FS`, so the framework stays a single artefact with the UI enabled. The SSE endpoint pushes one event per new run as it lands in the store — open `/` in two tabs and run an example; the second tab updates without reload.

## Gotchas

- `WithCaptureContent` is the gate for replay. If you record a run without it, `galdor scry replay <run-id>` returns `replay.ErrNoContent` and the user has to re-run.
- Stream spans end when the consumer drains the stream or calls `Close()` — not when `Stream()` returns. Token usage is recorded from the terminal `EventMessageStop`.
- `InstrumentTool` keeps the original `Name`/`Description`/`Schema` so registries can hold wrapped or unwrapped tools interchangeably.
- `TraceHooks[S]` uses a fresh ctx-key per invocation. Composing multiple hook sets (e.g., logging hooks and trace hooks) is safe — they don't collide.
- The SQLite exporter caps the connection pool to 1 writer; concurrent `ExportSpans` calls serialize but never `SQLITE_BUSY`.

## See also

- [provider](provider.md), [tool](tool.md), [graph](graph.md) — the surfaces being instrumented.
- [replay](replay.md) — consumes the captured content.
- [`examples/observability-trace`](../../examples/observability-trace/), [`examples/scry-store`](../../examples/scry-store/).
