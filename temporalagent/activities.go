package temporalagent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"

	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/guardrail"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// Activity names, as registered by Activities.Register.
const (
	GenerateActivity = "galdor.Generate"
	ToolActivity     = "galdor.RunTool"
	CompactActivity  = "galdor.Compact"
)

// Error types of the non-retryable application errors the activities
// return, for temporal.RetryPolicy.NonRetryableErrorTypes and for
// telling failures apart in workflow code.
const (
	// ErrTypeModel marks a model call that failing again will not fix:
	// bad credentials, an invalid request, a conversation longer than
	// the context window, an unsupported feature.
	ErrTypeModel = "galdor.ModelError"
	// ErrTypeBlocked marks a reply an output guard blocked.
	ErrTypeBlocked = "galdor.Blocked"
)

// ActivitiesConfig configures the worker side of an agent.
type ActivitiesConfig struct {
	// Provider serves model calls. Required. Turn off the provider's
	// own retries, if it has any, so Temporal's retry policy is the
	// only one.
	Provider provider.Provider

	// Tools are the tools the model may call. Optional.
	Tools *tool.Registry

	// Compact shortens the conversation when the workflow asks for it
	// (Input.Compact). Optional.
	Compact compact.Compactor

	// OutputGuards vet each model reply before it is returned to the
	// workflow. A blocked reply fails the run without retries.
	OutputGuards []guardrail.OutputGuard

	// HeartbeatInterval is how often a model call heartbeats while it
	// waits for the provider. Default 5s. Set the model activity's
	// HeartbeatTimeout above it.
	HeartbeatInterval time.Duration
}

// Activities run the agent's model calls and tool calls on a worker.
// Only the conversation travels through workflow history; the provider,
// its credentials and the tools stay on the worker.
type Activities struct {
	cfg      ActivitiesConfig
	toolDefs []schema.ToolDef
}

// NewActivities checks cfg and returns the activities.
func NewActivities(cfg ActivitiesConfig) (*Activities, error) {
	if cfg.Provider == nil {
		return nil, errors.New("temporalagent: ActivitiesConfig.Provider is required")
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 5 * time.Second
	}
	a := &Activities{cfg: cfg}
	if cfg.Tools != nil {
		defs, err := cfg.Tools.ToolDefs()
		if err != nil {
			return nil, fmt.Errorf("temporalagent: tool defs: %w", err)
		}
		a.toolDefs = defs
	}
	return a, nil
}

// Register registers the activities under their names.
func (a *Activities) Register(r worker.ActivityRegistry) {
	r.RegisterActivityWithOptions(a.Generate, activity.RegisterOptions{Name: GenerateActivity})
	r.RegisterActivityWithOptions(a.RunTool, activity.RegisterOptions{Name: ToolActivity})
	r.RegisterActivityWithOptions(a.CompactMessages, activity.RegisterOptions{Name: CompactActivity})
}

// ModelRequest is the input of the model activity. The tools are added
// on the worker, from ActivitiesConfig.Tools.
type ModelRequest struct {
	Model         string           `json:"model"`
	Messages      []schema.Message `json:"messages"`
	Temperature   *float64         `json:"temperature,omitempty"`
	TopP          *float64         `json:"top_p,omitempty"`
	MaxTokens     *int             `json:"max_tokens,omitempty"`
	StopSequences []string         `json:"stop_sequences,omitempty"`
	ForceToolUse  bool             `json:"force_tool_use,omitempty"`
	// ProviderTools declares tools the provider runs itself.
	ProviderTools []schema.ProviderTool `json:"provider_tools,omitempty"`
}

// ModelResponse is the output of the model activity.
type ModelResponse struct {
	Message    schema.Message    `json:"message"`
	Usage      schema.Usage      `json:"usage"`
	StopReason schema.StopReason `json:"stop_reason,omitempty"`
	Model      string            `json:"model,omitempty"`
}

// Generate makes one model call, heartbeating while it waits.
func (a *Activities) Generate(ctx context.Context, in ModelRequest) (ModelResponse, error) {
	req := provider.Request{
		Model:         in.Model,
		Messages:      in.Messages,
		Tools:         a.toolDefs,
		Temperature:   in.Temperature,
		TopP:          in.TopP,
		MaxTokens:     in.MaxTokens,
		StopSequences: in.StopSequences,
		ProviderTools: in.ProviderTools,
	}
	if len(a.toolDefs) > 0 {
		req.ToolChoice = provider.ToolChoiceAuto
		// Forced on the first model turn after a user message only: once
		// a tool result follows it, the model must be free to answer.
		if in.ForceToolUse && !toolsRanSinceUser(in.Messages) {
			req.ToolChoice = provider.ToolChoiceRequired
		}
	}
	stop := a.heartbeat(ctx)
	resp, err := a.cfg.Provider.Generate(ctx, req)
	stop()
	if err != nil {
		return ModelResponse{}, classify(err)
	}
	if err := guardrail.CheckOutput(ctx, a.cfg.OutputGuards, resp.Message); err != nil {
		return ModelResponse{}, temporal.NewNonRetryableApplicationError(err.Error(), ErrTypeBlocked, err)
	}
	return ModelResponse{Message: resp.Message, Usage: resp.Usage, StopReason: resp.StopReason, Model: resp.Model}, nil
}

// RunTool runs one tool call and returns the text the model receives.
// A tool's own error becomes that text, as in agent.NewReAct, so the
// model can react to it; the activity itself fails only when the call
// is canceled.
func (a *Activities) RunTool(ctx context.Context, call schema.ToolCall) (string, error) {
	if a.cfg.Tools == nil {
		return "error: no tools are configured", nil
	}
	res := tool.ExecuteCalls(ctx, a.cfg.Tools, []schema.ToolCall{call})
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return tool.AsToolResultMessages(res)[0].Text(), nil
}

// CompactMessages shortens the conversation with ActivitiesConfig.Compact.
// Without one it returns the messages unchanged.
func (a *Activities) CompactMessages(ctx context.Context, msgs []schema.Message) ([]schema.Message, error) {
	if a.cfg.Compact == nil {
		return msgs, nil
	}
	stop := a.heartbeat(ctx)
	defer stop()
	out, err := a.cfg.Compact.Compact(ctx, msgs)
	if err != nil {
		return nil, classify(err)
	}
	return out, nil
}

// heartbeat records heartbeats until the returned function is called.
func (a *Activities) heartbeat(ctx context.Context) func() {
	done := make(chan struct{})
	t := time.NewTicker(a.cfg.HeartbeatInterval)
	go func() {
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return func() { close(done) }
}

// classify marks provider failures that a retry cannot fix as
// non-retryable. Rate limits, server errors and network failures stay
// retryable.
func classify(err error) error {
	switch {
	case errors.Is(err, provider.ErrAuth),
		errors.Is(err, provider.ErrInvalidRequest),
		errors.Is(err, provider.ErrContextWindow),
		errors.Is(err, provider.ErrUnsupported):
		return temporal.NewNonRetryableApplicationError(err.Error(), ErrTypeModel, err)
	}
	return err
}

// toolsRanSinceUser reports whether a tool result follows the last user
// message of msgs.
func toolsRanSinceUser(msgs []schema.Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch msgs[i].Role {
		case schema.RoleTool:
			return true
		case schema.RoleUser:
			return false
		}
	}
	return false
}
