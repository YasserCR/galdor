# a2a

`pkg/a2a` implements the Agent2Agent (A2A) protocol, version **1.0**: how independently built agents discover each other and hand work to one another over HTTP. The package has both sides: a **Server** that exposes a galdor agent to any A2A client, and a **Client** that calls any A2A agent. It speaks the JSON-RPC binding.

The model is task-centric. A client sends a message; the agent answers with a task that tracks the work, and the client reads the result from the task's artifacts. The client can wait for the task to finish, poll it, or stream its updates. An agent describes itself in an **Agent Card** served at `/.well-known/agent-card.json`.

What's in scope: the Agent Card, `SendMessage`, `SendStreamingMessage`, `GetTask`, `ListTasks`, `CancelTask`, `SubscribeToTask` and `GetExtendedAgentCard` on both sides, plus text, file, URL and data parts. The client also calls the push-notification methods. The server does not send push notifications: it answers those methods with `PushNotificationNotSupportedError`.

## Core types

```go
type Task struct {
    ID        string
    ContextID string         // groups the tasks and messages of one conversation
    Status    TaskStatus     // State, an optional agent Message, Timestamp
    Artifacts []Artifact     // the task's outputs
    History   []Message
    Metadata  map[string]any
}

type Message struct {
    MessageID        string
    ContextID        string
    TaskID           string
    Role             Role // RoleUser, RoleAgent
    Parts            []Part
    Metadata         map[string]any
    Extensions       []string
    ReferenceTaskIDs []string
}

type Artifact struct {
    ArtifactID  string
    Name        string
    Description string
    Parts       []Part
    Metadata    map[string]any
}

// A Part holds exactly one of Text, Raw, URL or Data.
type Part struct {
    Text      string
    Raw       []byte          // sent as Base64
    URL       string
    Data      json.RawMessage // any JSON value
    Metadata  map[string]any
    Filename  string
    MediaType string
}

type Handler interface {
    Handle(ctx context.Context, t *Task) error
}
type HandlerFunc func(ctx context.Context, t *Task) error
```

Constructors: `TextPart(s)`, `FilePart(name, mediaType, bytes)`, `URLPart(url, name, mediaType)`, `DataPart(v)`, `UserText(s)`, `AgentText(s)`. `Part.Kind()` reports which content a part holds: `"text"`, `"raw"`, `"url"` or `"data"`. `Message.Text()` and `Artifact.Text()` join the text parts.

Task states:

| State | Meaning |
|---|---|
| `TaskStateSubmitted` | Created, not started. |
| `TaskStateWorking` | The handler is running. |
| `TaskStateInputRequired` | The agent waits for the client's next message. |
| `TaskStateAuthRequired` | The agent waits for the client to authenticate. |
| `TaskStateCompleted` | Finished. |
| `TaskStateFailed` | Finished with an error. |
| `TaskStateCanceled` | Canceled by a client. |
| `TaskStateRejected` | The agent declined the task. |

`State.Terminal()` reports the last four. A task in a terminal state accepts no more messages. `State.Interrupted()` reports input required and auth required.

## Exposing a galdor agent

The server is an `http.Handler`:

```go
import "github.com/YasserCR/galdor/pkg/a2a"

card := a2a.AgentCard{
    Name:        "galdor-helper",
    Description: "Answers questions about the product catalog.",
    Version:     "1.0.0",
    SupportedInterfaces: []a2a.AgentInterface{{
        URL:             "https://agents.example.com/a2a",
        ProtocolBinding: a2a.BindingJSONRPC,
        ProtocolVersion: a2a.ProtocolVersion,
    }},
    Capabilities: a2a.AgentCapabilities{Streaming: true},
    Skills: []a2a.AgentSkill{{
        ID: "qa", Name: "Q&A", Description: "Answers catalog questions", Tags: []string{"catalog"},
    }},
}

srv := a2a.NewServer(card, a2a.HandlerFunc(func(ctx context.Context, t *a2a.Task) error {
    question := t.History[len(t.History)-1].Text()
    answer, err := agent.Run(ctx, agentCfg, question)
    if err != nil {
        return err
    }
    t.AddArtifact(a2a.Artifact{Name: "answer", Parts: []a2a.Part{a2a.TextPart(answer)}})
    t.SetStatus(a2a.TaskStateCompleted, nil)
    return nil
}))
defer srv.Close()

http.ListenAndServe(":8080", srv)
```

Routes:

```
GET  /.well-known/agent-card.json   the Agent Card
POST <any other path>               JSON-RPC
```

`NewServer` publishes the card with these defaults filled in:

- `text/plain` input and output modes when none are given;
- empty lists for the required fields;
- `pushNotifications: false`.

The card is served with `Cache-Control: max-age=300` and an `ETag`, and a matching `If-None-Match` gets 304.

### The handler

The client's message is appended to `Task.History` and the state becomes working before the handler runs. Then:

- `SetStatus`, `AddArtifact` and `AppendArtifact` change the task and send each change to the clients streaming it.
- Assigning `t.Status` or `t.Artifacts` directly also works; those changes are sent when the handler returns.
- Returning nil without a terminal or interrupted state completes the task.
- Returning an error, or panicking, fails the task, with the error text as the status message.
- The context is canceled when a client cancels the task or the server closes.

The handler runs on a copy of the task. `GetTask` and `ListTasks` keep answering while it runs, and they see each change made through the methods above.

A turn that ends in `TaskStateInputRequired` pauses the task. The client continues it with a new message that carries the task's id, and the same handler runs again with the whole history:

```go
if needsConfirmation(last) {
    t.SetStatus(a2a.TaskStateInputRequired, &a2a.Message{
        Role: a2a.RoleAgent, Parts: []a2a.Part{a2a.TextPart("Confirm the transfer (yes/no).")},
    })
    return nil
}
```

### Streaming and cancellation

With `Capabilities.Streaming` set, `SendStreamingMessage` and `SubscribeToTask` answer with Server-Sent Events. The first event is the task. Status and artifact updates follow, in the order they happened.

A `SendStreamingMessage` stream ends when the turn ends. A `SubscribeToTask` stream stays open until the task reaches a terminal state. A client that disconnects does not stop the task. Without `Streaming`, both methods answer `UnsupportedOperationError`.

`CancelTask` moves the task to canceled and cancels the handler's context. A task already in a terminal state answers `TaskNotCancelableError`.

`Close` cancels every running handler, ends open streams and waits for the handlers to return. After `Close`, requests that would start work fail.

### Extended card and extensions

Set `Capabilities.ExtendedAgentCard` and `srv.ExtendedCard` to serve `GetExtendedAgentCard`. The server returns that card to any caller, so authenticate the request in middleware.

An extension marked `Required` in `Capabilities.Extensions` must be declared by the client in the `A2A-Extensions` header. A request without it gets `ExtensionSupportRequiredError`.

## Calling an A2A agent

```go
card, err := a2a.NewClient("https://agents.example.com").FetchAgentCard(ctx)
if err != nil {
    return err
}
c, err := a2a.NewClientFromCard(card) // the card's JSON-RPC interface and tenant
if err != nil {
    return err
}

task, err := c.SendTask(ctx, a2a.UserText("What does the Pro plan include?"))
if err != nil {
    return err
}
for _, a := range task.Artifacts {
    fmt.Println(a.Text())
}
```

`NewClient(url)` takes the JSON-RPC endpoint itself. Every request carries `A2A-Version: 1.0`.

`SendTask` waits until the task finishes or needs input, and returns it. Its options:

| Option | Effect |
|---|---|
| `WithTaskID(id)` | Continue an existing task, for instance one waiting for input. |
| `WithContextID(id)` | Start the task in an existing conversation. |
| `WithMetadata(map)` | Attach metadata to the request. |
| `WithReturnImmediately()` | Return the task as soon as it starts. |

The other client methods:

| Method | Returns |
|---|---|
| `SendMessage(ctx, req)` | `SendMessageResponse`: a `Task`, or a direct `Message` for agents that answer without one. |
| `SendStreamingMessage(ctx, req)` | `iter.Seq2[StreamResponse, error]`; each event holds one of `Task`, `Message`, `StatusUpdate`, `ArtifactUpdate`. |
| `SubscribeToTask(ctx, id)` | The same sequence, for a task already running. |
| `GetTask(ctx, id, n)` | The task with its last `n` messages; `0` for the agent's default, negative for none. |
| `ListTasks(ctx, req)` | A page of tasks, newest first; filter by context, state and time; pass `NextPageToken` back as `PageToken` until it is empty. |
| `CancelTask(ctx, id)` | The canceled task. |
| `GetExtendedAgentCard(ctx)` | The card for authenticated clients. |
| `CreateTaskPushNotificationConfig` and the other push methods | Webhook configuration, on agents that send push notifications. |

Streaming:

```go
req := a2a.SendMessageRequest{Message: a2a.UserText("Write the report")}
for ev, err := range c.SendStreamingMessage(ctx, req) {
    if err != nil {
        return err
    }
    if u := ev.ArtifactUpdate; u != nil {
        fmt.Print(u.Artifact.Text())
    }
}
```

Breaking out of the loop closes the stream without canceling the task.

Client options:

| Option | Effect |
|---|---|
| `WithHTTPClient(c)` | Replace the default client. The default times out after 60 seconds, so give streaming clients one without a `Timeout` and bound each call with its context. |
| `WithTenant(t)` | Set the tenant sent in every request. |
| `WithExtensions(uris...)` | Fill the `A2A-Extensions` header. |
| `WithTracer(t)` | Trace each call in a client span named after its method, and send its trace context in the W3C `traceparent` header. See [Tracing across agents](#tracing-across-agents). |

## Tracing across agents

A client with `WithTracer` and a server with `Tracer` set put both sides of a call in one trace. The client sends the trace context of the call's span in the `traceparent` header; the server continues it in a server span, and the handler's context carries that span, so the spans the agent starts are its children:

```go
// Caller's process
c := a2a.NewClient(url, a2a.WithTracer(tp.Tracer("planner")))

// Remote agent's process
srv := a2a.NewServer(card, handler)
srv.Tracer = tp.Tracer("weather")
```

Both spans are named after the JSON-RPC method (`SendMessage`, `SendStreamingMessage`, ...) and carry `rpc.system`, `rpc.method`, `server.address` and `server.port`. A streaming call's client span lasts until the stream ends. A failed call marks the client span as an error.

Propagation uses the W3C Trace Context format directly, so it needs no global OpenTelemetry propagator. Without `WithTracer` the client sends no trace headers, and without `Tracer` the server ignores them. A caller can name any trace in `traceparent`, so set `Tracer` where you are fine with callers placing your spans in their traces.

## Errors

An agent's JSON-RPC error comes back as `*a2a.Error`, with `Code`, `Message` and the raw `Data`. `Reason()` returns the `google.rpc.ErrorInfo` reason:

```go
var e *a2a.Error
if errors.As(err, &e) && e.Code == a2a.ErrCodeTaskNotFound {
    // e.Reason() == "TASK_NOT_FOUND"
}
```

| Code | Constant | When |
|---|---|---|
| -32001 | `ErrCodeTaskNotFound` | Unknown task id. |
| -32002 | `ErrCodeTaskNotCancelable` | Cancel of a task in a terminal state. |
| -32003 | `ErrCodePushNotificationNotSupported` | Push-notification methods on this server. |
| -32004 | `ErrCodeUnsupportedOperation` | A message to a task in a terminal state; streaming or the extended card when the card does not declare them. |
| -32005 | `ErrCodeContentTypeNotSupported` | A media type the agent does not accept. |
| -32006 | `ErrCodeInvalidAgentResponse` | An agent's reply that breaks the protocol. |
| -32007 | `ErrCodeExtendedAgentCardNotConfigured` | `ExtendedAgentCard` declared, `ExtendedCard` unset. |
| -32008 | `ErrCodeExtensionSupportRequired` | A required extension missing from `A2A-Extensions`. |
| -32009 | `ErrCodeVersionNotSupported` | `A2A-Version` other than 1.0. |
| -32602 | `ErrCodeInvalidParams` | A malformed request. The detail is a `google.rpc.BadRequest` naming the field. |

The server checks `A2A-Version` on every 1.0 method. A missing header means 0.3, which this server answers with -32009.

## Clients of the earlier protocol

The server also answers `tasks/send` and `tasks/get` in the earlier wire format, and serves the card at `/.well-known/agent.json` with its `url` field. Clients built on galdor v1.8 or earlier keep working against an upgraded server. The client speaks only 1.0, so upgrade servers before clients.

The earlier Go names still compile:

| Earlier name | Use instead |
|---|---|
| `TaskCompleted`, `TaskInputRequired`, and the other `Task*` states | `TaskStateCompleted`, `TaskStateInputRequired`, … |
| `Task.SessionID` | `ContextID` |
| `WithSessionID` | `WithContextID` |
| `Part.Type` | `Kind()` |
| `AgentCard.URL` | `SupportedInterfaces` |
| `ErrCodeInvalidTaskState` | `ErrCodeUnsupportedOperation`, `ErrCodeTaskNotCancelable` |
| `MethodTasksSend`, `MethodTasksGet` | `MethodSendMessage`, `MethodGetTask` |

What changed for code on the earlier API:

- The state constants hold the 1.0 values, such as `"TASK_STATE_COMPLETED"`. Code that compares states against string literals must use the constants.
- `WithTaskID` only continues an existing task. An unknown id is answered with `ErrCodeTaskNotFound`; the agent assigns the ids of new tasks.
- Continuing a task with a different context id is refused with `ErrCodeInvalidParams`.

## Gotchas

- Tasks live in memory: a single process holds them, and they are lost on restart. At 4096 tasks the oldest finished task is evicted. When every task is still active, new tasks are refused.
- Request bodies are capped at 4 MiB. The client refuses replies, cards and stream events over 4 MiB, and redirects to another host.
- The JSON-RPC binding answers HTTP 200 even for errors; the error lives in the envelope.
- Put results in artifacts. Messages are for the conversation: questions, progress, clarifications.
- `ListTasks` and `GetTask` return every task to every caller. Put authorization in front of the server when tasks belong to different users.

## See also

- [agent](agent.md), [council](council.md): in-process multi-agent.
- [mcp](mcp.md): the other JSON-RPC protocol galdor speaks, for tools rather than agents.
- [provider](provider.md): what a `Handler` typically calls.
