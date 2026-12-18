package temporalagent

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Names of the workflow and of its message handlers.
const (
	// WorkflowName is the name Register gives the agent workflow.
	WorkflowName = "galdor.Agent"
	// ApproveUpdate records a decision on a tool call waiting for
	// approval. Its arguments are the call ID and an agent.Approval.
	ApproveUpdate = "galdor.approve"
	// StateQuery returns a Snapshot of the run.
	StateQuery = "galdor.state"
)

// Input starts an agent run.
type Input struct {
	// Model is the model ID passed to the provider. Required.
	Model string `json:"model"`

	// Messages is the conversation so far: system prompts and the
	// user's request. Required.
	Messages []schema.Message `json:"messages"`

	// MaxIterations bounds the model calls of the run. Default 10.
	MaxIterations int `json:"max_iterations,omitempty"`

	// TokenBudget, when > 0, stops the run before a model call once
	// the run has used that many tokens.
	TokenBudget int `json:"token_budget,omitempty"`

	// Sampling parameters and stop sequences for every model call.
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"top_p,omitempty"`
	MaxTokens     *int     `json:"max_tokens,omitempty"`
	StopSequences []string `json:"stop_sequences,omitempty"`
	ForceToolUse  bool     `json:"force_tool_use,omitempty"`

	// ProviderTools declares tools the provider runs itself, such as
	// web search, on every model call. Their calls and results stay in
	// the assistant messages. When the provider pauses a long turn
	// (schema.StopReasonPauseTurn), the workflow sends the conversation
	// back so the model continues; each continuation counts toward
	// MaxIterations.
	ProviderTools []schema.ProviderTool `json:"provider_tools,omitempty"`

	// ApprovalTools names the tools whose calls wait for a person's
	// decision, sent with the ApproveUpdate update, before they run.
	ApprovalTools []string `json:"approval_tools,omitempty"`

	// Compact runs the compaction activity before every model call.
	Compact bool `json:"compact,omitempty"`

	// The rest carries a run across continue-as-new. Leave it zero
	// when starting a run.
	Iterations int                       `json:"iterations,omitempty"`
	Usage      schema.Usage              `json:"usage,omitempty"`
	Approvals  map[string]agent.Approval `json:"approvals,omitempty"`
}

// Result is the outcome of an agent run.
type Result struct {
	FinalText             string           `json:"final_text"`
	Messages              []schema.Message `json:"messages"`
	Usage                 schema.Usage     `json:"usage"`
	Iterations            int              `json:"iterations"`
	StoppedAtIterationCap bool             `json:"stopped_at_iteration_cap,omitempty"`
	StoppedAtBudget       bool             `json:"stopped_at_budget,omitempty"`
}

// Snapshot is what StateQuery returns.
type Snapshot struct {
	Messages   []schema.Message `json:"messages"`
	Usage      schema.Usage     `json:"usage"`
	Iterations int              `json:"iterations"`
	// AwaitingApproval lists the tool calls waiting for a decision.
	AwaitingApproval []schema.ToolCall `json:"awaiting_approval,omitempty"`
}

// WorkflowOptions configures how the workflow schedules activities.
type WorkflowOptions struct {
	// ModelActivity configures model calls. Default: 2 minutes per
	// attempt, a 30-second heartbeat timeout, and Temporal's default
	// retry policy minus ErrTypeModel and ErrTypeBlocked failures.
	ModelActivity workflow.ActivityOptions

	// ToolActivity configures tool calls. Default: 1 minute per
	// attempt, retried with Temporal's default policy.
	ToolActivity workflow.ActivityOptions

	// SequentialTools runs a turn's tool calls one at a time instead
	// of all at once.
	SequentialTools bool
}

func (o WorkflowOptions) withDefaults() WorkflowOptions {
	if o.ModelActivity.StartToCloseTimeout == 0 && o.ModelActivity.ScheduleToCloseTimeout == 0 {
		o.ModelActivity.StartToCloseTimeout = 2 * time.Minute
	}
	if o.ModelActivity.HeartbeatTimeout == 0 {
		o.ModelActivity.HeartbeatTimeout = 30 * time.Second
	}
	if o.ModelActivity.RetryPolicy == nil {
		o.ModelActivity.RetryPolicy = &temporal.RetryPolicy{NonRetryableErrorTypes: []string{ErrTypeModel, ErrTypeBlocked}}
	}
	if o.ToolActivity.StartToCloseTimeout == 0 && o.ToolActivity.ScheduleToCloseTimeout == 0 {
		o.ToolActivity.StartToCloseTimeout = time.Minute
	}
	return o
}

// Register registers the agent workflow, under WorkflowName, and the
// activities on a worker.
func Register(w worker.Registry, acts *Activities, opts WorkflowOptions) {
	w.RegisterWorkflowWithOptions(Workflow(opts), workflow.RegisterOptions{Name: WorkflowName})
	acts.Register(w)
}

// Workflow returns the agent workflow function: a ReAct loop in which
// every model call and every tool call is an activity, so a run
// survives worker restarts and resumes where it stopped.
//
// Calls to tools named in Input.ApprovalTools wait until a decision for
// each arrives through the ApproveUpdate update. When the server
// suggests it, the run continues as new, carrying its conversation.
func Workflow(opts WorkflowOptions) func(workflow.Context, Input) (Result, error) {
	opts = opts.withDefaults()
	return func(ctx workflow.Context, in Input) (Result, error) {
		return run(ctx, opts, in)
	}
}

func run(ctx workflow.Context, opts WorkflowOptions, in Input) (Result, error) {
	if in.Model == "" {
		return Result{}, temporal.NewNonRetryableApplicationError("temporalagent: Input.Model is required", "galdor.InvalidInput", nil)
	}
	maxIter := in.MaxIterations
	if maxIter <= 0 {
		maxIter = 10
	}
	st := in
	if st.Approvals == nil {
		st.Approvals = map[string]agent.Approval{}
	}
	needsApproval := func(c schema.ToolCall) bool { return slices.Contains(st.ApprovalTools, c.Name) }
	awaiting := func() []schema.ToolCall {
		var out []schema.ToolCall
		for _, c := range pending(st.Messages) {
			if _, decided := st.Approvals[c.ID]; !decided && needsApproval(c) {
				out = append(out, c)
			}
		}
		return out
	}

	if err := workflow.SetQueryHandler(ctx, StateQuery, func() (Snapshot, error) {
		return Snapshot{Messages: st.Messages, Usage: st.Usage, Iterations: st.Iterations, AwaitingApproval: awaiting()}, nil
	}); err != nil {
		return Result{}, err
	}
	if err := workflow.SetUpdateHandlerWithOptions(ctx, ApproveUpdate,
		func(_ workflow.Context, callID string, d agent.Approval) error {
			st.Approvals[callID] = d
			return nil
		},
		workflow.UpdateHandlerOptions{
			Validator: func(_ workflow.Context, callID string, _ agent.Approval) error {
				for _, c := range awaiting() {
					if c.ID == callID {
						return nil
					}
				}
				return fmt.Errorf("no tool call %q is waiting for approval", callID)
			},
			Description: "Approve or deny a tool call that is waiting for approval.",
		}); err != nil {
		return Result{}, err
	}

	modelCtx := workflow.WithActivityOptions(ctx, opts.ModelActivity)
	toolCtx := workflow.WithActivityOptions(ctx, opts.ToolActivity)
	res := func() Result {
		return Result{Messages: st.Messages, Usage: st.Usage, Iterations: st.Iterations}
	}

	// pausedText keeps the text of the paused replies of the current
	// turn, so FinalText holds the whole turn's answer.
	var pausedText strings.Builder
	for {
		if calls := pending(st.Messages); len(calls) > 0 {
			if st.Iterations >= maxIter {
				r := res()
				r.StoppedAtIterationCap = true
				r.FinalText = lastText(st.Messages)
				return r, nil
			}
			if err := workflow.Await(ctx, func() bool { return len(awaiting()) == 0 }); err != nil {
				return res(), err
			}
			results, err := runTools(toolCtx, opts, calls, st.Approvals, needsApproval)
			if err != nil {
				return res(), err
			}
			st.Messages = append(st.Messages, results...)

			if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
				if err := workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) }); err != nil {
					return res(), err
				}
				return Result{}, workflow.NewContinueAsNewError(ctx, WorkflowName, st)
			}
		}

		if st.TokenBudget > 0 && st.Usage.Total() >= st.TokenBudget {
			r := res()
			r.StoppedAtBudget = true
			r.FinalText = pausedText.String()
			return r, nil
		}
		if st.Compact {
			var msgs []schema.Message
			if err := workflow.ExecuteActivity(modelCtx, CompactActivity, st.Messages).Get(ctx, &msgs); err != nil {
				return res(), err
			}
			st.Messages = msgs
		}
		var out ModelResponse
		err := workflow.ExecuteActivity(modelCtx, GenerateActivity, ModelRequest{
			Model: st.Model, Messages: st.Messages,
			Temperature: st.Temperature, TopP: st.TopP, MaxTokens: st.MaxTokens,
			StopSequences: st.StopSequences, ForceToolUse: st.ForceToolUse,
			ProviderTools: st.ProviderTools,
		}).Get(ctx, &out)
		if err != nil {
			return res(), err
		}
		st.Messages = append(st.Messages, out.Message)
		st.Usage = st.Usage.Add(out.Usage)
		st.Iterations++
		if out.StopReason == schema.StopReasonPauseTurn && len(out.Message.ToolCalls) == 0 {
			// A paused turn continues when the provider gets the
			// conversation back with the paused reply appended.
			pausedText.WriteString(out.Message.Text())
			if st.Iterations >= maxIter {
				r := res()
				r.StoppedAtIterationCap = true
				r.FinalText = pausedText.String()
				return r, nil
			}
			continue
		}
		if len(out.Message.ToolCalls) == 0 {
			r := res()
			r.FinalText = pausedText.String() + out.Message.Text()
			return r, nil
		}
		pausedText.Reset()
	}
}

// runTools runs the calls, approved ones as activities, and returns
// their results in call order.
func runTools(ctx workflow.Context, opts WorkflowOptions, calls []schema.ToolCall,
	approvals map[string]agent.Approval, needsApproval func(schema.ToolCall) bool) ([]schema.Message, error) {
	texts := make([]string, len(calls))
	futures := make([]workflow.Future, len(calls))
	for i, c := range calls {
		if needsApproval(c) {
			if d := approvals[c.ID]; !d.Approved {
				texts[i] = "error: a person denied this tool call; it did not run"
				if d.Reason != "" {
					texts[i] += ": " + d.Reason
				}
				continue
			}
		}
		futures[i] = workflow.ExecuteActivity(ctx, ToolActivity, c)
		if opts.SequentialTools {
			if err := futures[i].Get(ctx, &texts[i]); err != nil {
				return nil, err
			}
			futures[i] = nil
		}
	}
	var errs []error
	for i, f := range futures {
		if f == nil {
			continue
		}
		if err := f.Get(ctx, &texts[i]); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	out := make([]schema.Message, len(calls))
	for i, c := range calls {
		out[i] = schema.ToolResultMessage(c.ID, texts[i])
	}
	return out, nil
}

// pending returns the latest assistant turn's tool calls that no tool
// result answers yet.
func pending(msgs []schema.Message) []schema.ToolCall {
	return agent.State{Messages: msgs}.PendingToolCalls()
}

func lastText(msgs []schema.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == schema.RoleAssistant {
			return msgs[i].Text()
		}
	}
	return ""
}
