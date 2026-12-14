# AG-UI

`pkg/agui` serves a galdor agent over [AG-UI](https://docs.ag-ui.com) 1.0, the protocol agent front ends such as CopilotKit use to talk to an agent backend. The client posts a `RunAgentInput` with the conversation; the handler runs the agent and streams the run back as server-sent events: text as it is generated, tool calls and their results, and how the run ended.

## The shape

```go
type Config struct {
    Agent        agent.Config // the agent each run uses
    System       []string     // system prompts placed before the client's conversation
    ExposeErrors bool         // send error text to the client in RUN_ERROR
    Logger       *slog.Logger
}

func NewHandler(cfg Config) (*Handler, error)
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request)

func InputFromContext(ctx context.Context) (*RunAgentInput, bool)

const ProtocolVersion = "1.0"
const InterruptReasonApproval = "tool_approval"
```

## Things you do with it

### 1. Serve an agent

```go
h, err := agui.NewHandler(agui.Config{
    Agent:  agent.Config{Provider: p, Model: "claude-sonnet-5-5", Tools: reg},
    System: []string{"You help users plan trips."},
})
if err != nil { return err }
http.Handle("/agent", h)
```

Each POST is one run. The handler accepts only `POST` with a JSON body. It answers `400` for a malformed input, before the stream opens. Once the stream is open, a failure is reported in the stream as `RUN_ERROR`.

When the provider supports streaming, text and tool-call arguments go out as they are generated. Otherwise each reply goes out whole when the model call finishes, preceded by its reasoning when the provider returns any.

### 2. Frontend tools

Tools the client sends in `RunAgentInput.tools` are offered to the model next to the agent's own tools. When the model calls one, the handler streams the call, runs any of the model's other calls that are server tools, and finishes the run with `outcome.pendingToolCallIds`. The client runs the tool and starts the next run with the full history, including a `tool` message carrying the result.

The agent's own tools run on the server. Each result is streamed as `TOOL_CALL_RESULT`.

### 3. Approvals as interrupts

With `agent.Config.NeedsApproval` set and no `Approve`, a run that reaches a call needing approval finishes with an `interrupt` outcome. It carries one interrupt per waiting call, with `reason` `"tool_approval"`, the call's ID as both `id` and `toolCallId`, and a response schema of `{"approved": boolean, "reason": string}`.

The client answers in the next run's `resume` field and sends the history up to the assistant message with the calls:

```json
"resume": [{"interruptId": "call_1", "status": "resolved", "payload": {"approved": true}}]
```

`resolved` approves the call unless the payload says `"approved": false`. `cancelled` denies it. The approved calls then run without another model call.

### 4. Read client state from a tool

Tools receive the request's context. `InputFromContext` returns the run input, so a tool can read the client's `state` or `forwardedProps`:

```go
func(ctx context.Context, in Query) (Result, error) {
    if run, ok := agui.InputFromContext(ctx); ok {
        var st AppState
        _ = json.Unmarshal(run.State, &st)
        ...
    }
}
```

## Message mapping

| AG-UI role | Becomes |
|---|---|
| `system`, `developer` | a system message |
| `user` | a user message; text and image parts (data or URL) |
| `assistant` | an assistant message with its text and tool calls |
| `tool` | a tool result; an `error` field is prefixed with `error:` |
| `activity`, `reasoning` | dropped |

Entries in `context` become one system message that lists each description and value.

## Gotchas

- **No server-side history.** The client sends the whole conversation on every run, as the protocol intends. Keep the state the client needs on the client, or look it up by `threadId` in your own store.
- **Errors are hidden by default.** `RUN_ERROR` carries a generic message unless `ExposeErrors` is set. The full error goes to `Logger`.
- **Audio, video and document parts are rejected** with `400`. Only text and image parts are supported in messages.
- **Output guards run after streaming.** Text has already reached the client when a guard blocks the reply; the run then ends with `RUN_ERROR`.
- **Events are SSE only.** The optional protobuf encoding is not offered; clients that ask for it get SSE, which the protocol allows.
- **Mount your own authentication.** The protocol leaves it to the transport; wrap the handler in your middleware.

## See also

- [Agent](agent.md) — `ClientTools`, `NeedsApproval` and `OnStream`, which the handler builds on.
- [A2A](a2a.md) — exposing an agent to other agents rather than to a user interface.
