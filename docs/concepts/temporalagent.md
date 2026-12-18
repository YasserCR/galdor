# Temporal agent

`temporalagent` runs a galdor agent as a [Temporal](https://temporal.io) workflow, so a long run survives crashes, deploys and restarts. It is a separate module, `github.com/YasserCR/galdor/temporalagent`, so the core does not depend on the Temporal SDK.

The workflow holds the ReAct loop and the conversation. Each model call and each tool call is an activity that runs on a worker, where the provider, its credentials and the tools live. Only the conversation travels through workflow history.

## The shape

```go
type ActivitiesConfig struct {
    Provider          provider.Provider // required
    Tools             *tool.Registry
    Compact           compact.Compactor
    OutputGuards      []guardrail.OutputGuard
    HeartbeatInterval time.Duration     // default 5s
}
func NewActivities(cfg ActivitiesConfig) (*Activities, error)

type WorkflowOptions struct {
    ModelActivity   workflow.ActivityOptions // default 2m per attempt, 30s heartbeat timeout
    ToolActivity    workflow.ActivityOptions // default 1m per attempt
    SequentialTools bool
}
func Register(w worker.Registry, acts *Activities, opts WorkflowOptions)
func Workflow(opts WorkflowOptions) func(workflow.Context, Input) (Result, error)

type Input struct {
    Model         string
    Messages      []schema.Message
    MaxIterations int      // default 10
    TokenBudget   int
    Temperature, TopP *float64
    MaxTokens     *int
    StopSequences []string
    ForceToolUse  bool
    ProviderTools []schema.ProviderTool // web search, fetch, code the provider runs
    ApprovalTools []string // tools whose calls wait for a decision
    Compact       bool     // run the compaction activity before each model call
}

type Result struct {
    FinalText             string
    Messages              []schema.Message
    Usage                 schema.Usage
    Iterations            int
    StoppedAtIterationCap bool
    StoppedAtBudget       bool
}

const (
    WorkflowName  = "galdor.Agent"
    ApproveUpdate = "galdor.approve"
    StateQuery    = "galdor.state"
)
```

## Things you do with it

### 1. Run a worker

```go
c, err := client.Dial(client.Options{})
if err != nil { return err }
defer c.Close()

acts, err := temporalagent.NewActivities(temporalagent.ActivitiesConfig{Provider: p, Tools: reg})
if err != nil { return err }

w := worker.New(c, "agents", worker.Options{})
temporalagent.Register(w, acts, temporalagent.WorkflowOptions{})
return w.Run(worker.InterruptCh())
```

### 2. Start a run

```go
run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: "reconcile-2026-11", TaskQueue: "agents"},
    temporalagent.WorkflowName, temporalagent.Input{
        Model:    "claude-sonnet-5-5",
        Messages: []schema.Message{schema.UserMessage("Reconcile last month's invoices.")},
    })
if err != nil { return err }

var res temporalagent.Result
err = run.Get(ctx, &res)
```

### 3. Approve tool calls

Name the tools in `Input.ApprovalTools`. A turn that calls one of them waits until each such call has a decision. Read the waiting calls with the `StateQuery` query and answer each with the `ApproveUpdate` update:

```go
v, err := c.QueryWorkflow(ctx, workflowID, "", temporalagent.StateQuery)
var snap temporalagent.Snapshot
_ = v.Get(&snap)

for _, call := range snap.AwaitingApproval {
    h, err := c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
        WorkflowID:   workflowID,
        UpdateName:   temporalagent.ApproveUpdate,
        Args:         []any{call.ID, agent.Approval{Approved: true}},
        WaitForStage: client.WorkflowUpdateStageCompleted,
    })
    ...
}
```

The update is rejected for a call ID that is not waiting. A denied call does not run; the model receives a tool result saying so.

### 4. Long runs

Every model call carries the whole conversation, and Temporal caps a payload at 2 MB by default. For long runs, set `ActivitiesConfig.Compact` and `Input.Compact` so the conversation is shortened before each model call, or configure external payload storage on the client and worker.

`Input.ProviderTools` declares tools the provider runs on its own servers, such as web search, on every model call. When the provider pauses a long turn (`schema.StopReasonPauseTurn`), the workflow sends the conversation back so the model continues; each continuation counts toward `MaxIterations`. See [Provider tools](provider-tools.md).

When the server suggests it, the workflow continues as new after a tool turn, carrying the conversation, usage and decisions, so its history stays short.

## Retries and errors

Model calls are retried by the model activity's retry policy. Failures a retry cannot fix are non-retryable application errors:

| Error type | Cause |
|---|---|
| `galdor.ModelError` (`ErrTypeModel`) | bad credentials, an invalid request, a full context window, an unsupported feature |
| `galdor.Blocked` (`ErrTypeBlocked`) | an output guard blocked the reply |

Rate limits, server errors and network failures stay retryable. A tool's own error is not an activity failure: it becomes the tool result, as in `agent.NewReAct`, so the model can react.

## Gotchas

- **Turn off the provider's retries.** galdor providers retry on their own; with Temporal retrying too, a failing call is attempted many times. Configure the provider with no retries on the worker.
- **Input guards do not run in the workflow.** Run them on the user's message before you start it. Output guards run in the model activity.
- **Use the same converter everywhere.** The client, the workers and any replayer must share the data converter and payload storage settings.
- **Changing the loop is a workflow change.** Upgrading `temporalagent` can change the workflow's commands; deploy with Temporal worker versioning so running workflows finish on the old code.

## See also

- [Agent](agent.md) — the in-process loop with the same semantics.
- [Compact](compact.md) — keeping payloads small.
- [Human-in-the-loop pattern](../patterns/human-in-the-loop.md) — approvals without Temporal.
