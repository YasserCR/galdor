package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/guardrail"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// State is the value that flows through the ReAct graph. Construct
// it with the seed conversation (system + user) and pass it to
// Invoke / Stream. The runtime appends each assistant turn and each
// tool-result batch as the loop iterates.
type State struct {
	// Messages is the running conversation.
	Messages []schema.Message

	// FinalText is populated when the loop terminates with an
	// assistant message that has no tool calls. It mirrors the last
	// message's Text() and exists as a convenience for callers.
	FinalText string

	// Iterations counts how many times the model node executed in
	// this run.
	Iterations int

	// InputGuarded is the index into Messages up to which input guards
	// have already run. The model node vets user messages from this
	// watermark on and then advances it, so re-invoking the runnable
	// with a carried-over State guards newly appended user turns
	// exactly once instead of skipping or re-judging them. Leave it
	// zero when seeding a fresh State.
	InputGuarded int

	// InputGuardedDigest fingerprints Messages[:InputGuarded] as they
	// were when input guards last ran. It is maintained by the runtime;
	// leave it empty. Carry it over with the rest of the State (it
	// survives checkpoints and JSON): when the history no longer
	// matches it — trimmed to a window, reordered or rewritten between
	// invocations — the watermark no longer says which messages were
	// vetted, so every user message present is vetted again rather than
	// letting a new turn slip below a stale position. When it is empty
	// the watermark is trusted as is.
	InputGuardedDigest string

	// StoppedAtIterationCap is set when the loop terminated because it
	// hit MaxIterations while the model's last turn still had pending
	// tool calls, or was a paused turn the provider had yet to finish —
	// i.e. the run was truncated, not completed. FinalText will be a
	// best-effort value (often empty) in that case. Run surfaces this as
	// ErrMaxIterations.
	StoppedAtIterationCap bool

	// Usage totals the tokens the model calls of this run reported,
	// across invocations when the State is carried over. Tokens spent
	// by a Compactor are not included.
	Usage schema.Usage

	// StoppedAtBudget is set when the loop stopped because Usage had
	// reached Config.TokenBudget. Run surfaces this as ErrTokenBudget.
	StoppedAtBudget bool

	// Compactions counts how many times Config.Compact shortened
	// Messages.
	Compactions int

	// Approvals holds people's decisions on tool calls, keyed by
	// schema.ToolCall.ID. Fill it in while the run is paused for
	// approval (see Config.NeedsApproval), then resume.
	Approvals map[string]Approval
}

// Approval is a person's decision on one tool call.
type Approval struct {
	// Approved lets the call run. A denied call does not run; the model
	// receives a tool result saying it was denied.
	Approved bool

	// Reason is passed on to the model with a denial. Optional.
	Reason string
}

// PendingToolCalls returns the tool calls of the latest assistant turn
// that no tool-result message answers yet, or nil when there are none.
// They are the calls waiting for approval, or for the caller to run
// them when they are Config.ClientTools.
func (s State) PendingToolCalls() []schema.ToolCall {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := s.Messages[i]
		if m.Role == schema.RoleTool {
			continue
		}
		if m.Role != schema.RoleAssistant || len(m.ToolCalls) == 0 {
			return nil
		}
		answered := map[string]bool{}
		for _, r := range s.Messages[i+1:] {
			answered[r.ToolCallID] = true
		}
		var out []schema.ToolCall
		for _, c := range m.ToolCalls {
			if !answered[c.ID] {
				out = append(out, c)
			}
		}
		return out
	}
	return nil
}

// messagesDigest fingerprints a conversation prefix, so the model node
// can tell whether the messages below the InputGuarded watermark are
// still the ones it vetted. It returns "" when the messages cannot be
// encoded, which makes the watermark trusted as is.
func messagesDigest(msgs []schema.Message) string {
	b, err := json.Marshal(msgs)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ErrMaxIterations is returned by Run when the loop stopped at
// MaxIterations with tool calls still pending or a paused turn
// unfinished, so an empty result isn't mistaken for a completed (empty)
// answer.
var ErrMaxIterations = errors.New("agent: stopped at MaxIterations before the turn finished")

// ErrTokenBudget is returned by Run when the loop stopped because the
// run had used Config.TokenBudget tokens.
var ErrTokenBudget = errors.New("agent: stopped at TokenBudget")

// ErrClientToolCalls is returned by Run when the loop stopped because
// the model called one of Config.ClientTools, which the caller must run.
var ErrClientToolCalls = errors.New("agent: stopped with client tool calls to run")

// ErrApprovalPending is returned when a run resumed past an approval
// pause without a decision in State.Approvals for every tool call that
// needs one.
var ErrApprovalPending = errors.New("agent: tool calls are waiting for approval")

// Config configures the ReAct loop.
type Config struct {
	// Provider is required.
	Provider provider.Provider

	// Tools is optional. When non-nil, the registry's ToolDefs are
	// attached to each model call and the model is free to call
	// tools.
	Tools *tool.Registry

	// ProviderTools declares tools the provider runs itself, such as web
	// search, on every model call (provider.Request.ProviderTools). The
	// loop does not execute them: their calls and results stay in the
	// assistant messages. When the provider pauses a long turn
	// (schema.StopReasonPauseTurn), the loop sends the conversation back
	// so the model continues; each continuation counts toward
	// MaxIterations.
	ProviderTools []schema.ProviderTool

	// Model is the model ID forwarded as provider.Request.Model.
	// Required.
	Model string

	// MaxIterations bounds the number of model<->tools cycles. The
	// loop terminates with the current state once the cap is hit,
	// even if the model would have asked for more tool calls.
	// Default 10.
	MaxIterations int

	// Optional sampling parameters forwarded to provider.Request.
	Temperature *float64
	TopP        *float64
	MaxTokens   *int

	// StopSequences, when non-nil, is forwarded as
	// provider.Request.StopSequences.
	StopSequences []string

	// ForceToolUse, when true, sets provider.Request.ToolChoice to
	// ToolChoiceRequired so the first model turn after each user message
	// must invoke a tool; once a tool result follows that message, the
	// choice is ToolChoiceAuto and the model can answer. Useful for
	// "always answer through tools" agents; default is ToolChoiceAuto
	// when Tools is set, none otherwise. Some models reject
	// a forced tool choice and get "auto" instead (see the provider's
	// docs); there the tool call is not guaranteed.
	ForceToolUse bool

	// InputGuards validate each user message before it first reaches
	// the model: the seed conversation on the first turn, plus any user
	// messages appended before a later re-invocation with a carried-over
	// State. They run in order; the first non-nil error blocks the run
	// (matchable with errors.Is(err, guardrail.ErrBlocked)). Optional.
	InputGuards []guardrail.InputGuard

	// OutputGuards validate every assistant message produced by the
	// model before it is recorded or returned. They run in order; the
	// first non-nil error blocks the run. Optional.
	OutputGuards []guardrail.OutputGuard

	// Compact, when set, may shorten the conversation before each model
	// call, for example compact.Summarize or compact.Window. The
	// shortened conversation replaces State.Messages. Optional.
	Compact compact.Compactor

	// TokenBudget, when > 0, stops the loop before a model call once
	// State.Usage.Total() has reached it. A single call can overshoot
	// the budget; it bounds when the loop stops, not what one call
	// spends. Run returns ErrTokenBudget.
	TokenBudget int

	// NeedsApproval, when set, picks the tool calls a person must
	// approve before they run. Calls it returns false for run as usual.
	//
	// With Approve set, Approve is asked for each such call and the run
	// carries on. Without it, the run pauses before running tools and
	// returns graph.ErrInterrupted. Read the calls with
	// State.PendingToolCalls, record a decision for each in
	// State.Approvals, and continue: with a Checkpointer, through
	// Resume with OverrideState; without one, by invoking again with
	// the returned State. The pending calls then run without another
	// model call.
	NeedsApproval func(schema.ToolCall) bool

	// Approve decides on a tool call that NeedsApproval selected, while
	// the run waits. Use it when a person can answer right away, as in
	// a terminal prompt. With NeedsApproval nil, every call is asked
	// about. Returning an error fails the run.
	Approve func(ctx context.Context, call schema.ToolCall) (Approval, error)

	// ClientTools are tools the model may call that the caller runs
	// itself, such as tools that live in a user interface. They are
	// offered to the model next to Tools. When the model calls one, the
	// loop runs any of its other calls from Tools and stops; the calls
	// left are State.PendingToolCalls. Append a tool-result message for
	// each and invoke again to continue. Names must not repeat a name
	// in Tools.
	ClientTools []schema.ToolDef

	// OnStream, when set, makes each model call stream if the provider
	// supports it, and receives every stream event as it arrives. The
	// reply is assembled from the events afterwards, so output guards
	// vet it only after its text has been passed on. With a provider
	// that does not stream, OnStream is not called.
	OnStream func(provider.Event)
}

func (cfg *Config) validate() error {
	if cfg.Provider == nil {
		return errors.New("agent: Config.Provider is required")
	}
	if cfg.Model == "" {
		return errors.New("agent: Config.Model is required")
	}
	// Capability-aware validation: catch obvious mismatches at
	// construction instead of waiting for the first provider call
	// to fail with a less informative error.
	caps := cfg.Provider.Capabilities()
	if cfg.Tools != nil && !caps.ToolCalling {
		return fmt.Errorf("agent: provider %q does not support tool calling (Capabilities.ToolCalling=false) but Config.Tools is set",
			cfg.Provider.Name())
	}
	if cfg.ForceToolUse && cfg.Tools == nil {
		return errors.New("agent: Config.ForceToolUse=true requires Config.Tools to be set")
	}
	if (cfg.NeedsApproval != nil || cfg.Approve != nil) && cfg.Tools == nil {
		return errors.New("agent: Config.NeedsApproval and Config.Approve require Config.Tools to be set")
	}
	if cfg.TokenBudget < 0 {
		return fmt.Errorf("agent: Config.TokenBudget must be >= 0 (got %d)", cfg.TokenBudget)
	}
	if cfg.MaxIterations < 0 {
		return fmt.Errorf("agent: Config.MaxIterations must be >= 0 (got %d); use 0 for the default", cfg.MaxIterations)
	}
	return nil
}

// NewReAct compiles a graph.Runnable[State] that implements the
// classic ReAct loop:
//
//	START -> model
//	model -> (tool calls?  tools  :  END)
//	tools -> model
//
// The returned Runnable can be driven exactly like any other:
// Invoke / Stream / InvokeWith / Resume all work, so checkpointing,
// streaming and human-in-the-loop integration come for free.
func NewReAct(cfg Config) (*graph.Runnable[State], error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	maxIter := cfg.MaxIterations
	if maxIter <= 0 {
		maxIter = 10
	}

	var toolDefs []schema.ToolDef
	if cfg.Tools != nil {
		defs, err := cfg.Tools.ToolDefs()
		if err != nil {
			return nil, fmt.Errorf("agent: build tool defs: %w", err)
		}
		toolDefs = defs
	}
	client := map[string]bool{}
	for _, d := range cfg.ClientTools {
		if d.Name == "" {
			return nil, errors.New("agent: Config.ClientTools has a tool without a name")
		}
		if client[d.Name] {
			return nil, fmt.Errorf("agent: Config.ClientTools names %q twice", d.Name)
		}
		if cfg.Tools != nil {
			if _, dup := cfg.Tools.Get(d.Name); dup {
				return nil, fmt.Errorf("agent: %q is in both Config.Tools and Config.ClientTools", d.Name)
			}
		}
		client[d.Name] = true
		toolDefs = append(toolDefs, d)
	}
	// serverCalls returns the pending calls the tools node runs.
	serverCalls := func(s State) []schema.ToolCall {
		var out []schema.ToolCall
		for _, c := range s.PendingToolCalls() {
			if !client[c.Name] {
				out = append(out, c)
			}
		}
		return out
	}
	streaming := cfg.OnStream != nil && cfg.Provider.Capabilities().Streaming

	needsApproval := cfg.NeedsApproval
	if needsApproval == nil && cfg.Approve != nil {
		needsApproval = func(schema.ToolCall) bool { return true }
	}
	// awaitingDecision reports whether a pending call needs a decision
	// that only a paused run can collect.
	awaitingDecision := func(s State) bool {
		if needsApproval == nil || cfg.Approve != nil {
			return false
		}
		for _, c := range serverCalls(s) {
			if _, decided := s.Approvals[c.ID]; !decided && needsApproval(c) {
				return true
			}
		}
		return false
	}

	modelNode := func(ctx context.Context, s State) (State, error) {
		// Vet every user message appended since the InputGuarded
		// watermark: the seed conversation on the first turn, and any
		// user turns the caller added before re-invoking with a
		// carried-over State. Tool-result and assistant messages are
		// not input, so mid-run turns add nothing to check.
		if len(cfg.InputGuards) > 0 {
			from := min(s.InputGuarded, len(s.Messages))
			if s.InputGuardedDigest != "" && s.InputGuardedDigest != messagesDigest(s.Messages[:from]) {
				from = 0
			}
			for _, m := range s.Messages[from:] {
				if m.Role != schema.RoleUser {
					continue
				}
				if err := guardrail.CheckInput(ctx, cfg.InputGuards, m); err != nil {
					return s, err
				}
			}
			s.InputGuardedDigest = messagesDigest(s.Messages)
		}
		s.InputGuarded = len(s.Messages)

		// A State that ends with tool calls not yet answered (a run
		// resumed after an approval pause, or waiting on client tools)
		// does not ask the model again: the router runs the calls or
		// stops.
		if len(s.PendingToolCalls()) > 0 {
			return s, nil
		}
		s.StoppedAtBudget = cfg.TokenBudget > 0 && s.Usage.Total() >= cfg.TokenBudget
		if s.StoppedAtBudget {
			return s, nil
		}
		if cfg.Compact != nil {
			msgs, err := cfg.Compact.Compact(ctx, s.Messages)
			if err != nil {
				return s, fmt.Errorf("agent: compact: %w", err)
			}
			if !sameMessages(msgs, s.Messages) {
				s.Messages = msgs
				s.Compactions++
				// The compacted history holds only messages already vetted
				// (and text the runtime wrote), so it becomes the new
				// guarded prefix.
				s.InputGuarded = len(s.Messages)
				if len(cfg.InputGuards) > 0 {
					s.InputGuardedDigest = messagesDigest(s.Messages)
				}
			}
		}

		// A provider running provider tools may pause a long turn
		// (StopReasonPauseTurn); it continues when it gets the
		// conversation back with the paused reply appended. Each
		// continuation is one more model call and counts as an
		// iteration. pausedText keeps the text of the paused replies, so
		// FinalText holds the whole turn's answer.
		var pausedText strings.Builder
		for {
			req := provider.Request{
				Model:         cfg.Model,
				Messages:      s.Messages,
				Tools:         toolDefs,
				ProviderTools: cfg.ProviderTools,
				Temperature:   cfg.Temperature,
				TopP:          cfg.TopP,
				MaxTokens:     cfg.MaxTokens,
				StopSequences: cfg.StopSequences,
			}
			switch {
			case cfg.ForceToolUse && len(toolDefs) > 0 && !toolsRanSinceUser(s.Messages):
				req.ToolChoice = provider.ToolChoiceRequired
			case len(toolDefs) > 0:
				req.ToolChoice = provider.ToolChoiceAuto
			}

			var resp *provider.Response
			var err error
			if streaming {
				resp, err = streamCall(ctx, cfg.Provider, req, cfg.OnStream)
			} else {
				resp, err = cfg.Provider.Generate(ctx, req)
			}
			if err != nil {
				return s, fmt.Errorf("agent: model: %w", err)
			}
			if err := guardrail.CheckOutput(ctx, cfg.OutputGuards, resp.Message); err != nil {
				return s, err
			}
			s.Messages = append(s.Messages, resp.Message)
			s.Usage = s.Usage.Add(resp.Usage)
			s.Iterations++
			if resp.StopReason == schema.StopReasonPauseTurn && len(resp.Message.ToolCalls) == 0 {
				pausedText.WriteString(resp.Message.Text())
				s.StoppedAtBudget = cfg.TokenBudget > 0 && s.Usage.Total() >= cfg.TokenBudget
				if s.StoppedAtBudget {
					s.FinalText = pausedText.String()
					return s, nil
				}
				if s.Iterations >= maxIter {
					s.StoppedAtIterationCap = true
					s.FinalText = pausedText.String()
					return s, nil
				}
				continue
			}
			if len(resp.Message.ToolCalls) == 0 {
				s.FinalText = pausedText.String() + resp.Message.Text()
			} else if s.Iterations >= maxIter && len(serverCalls(s)) > 0 {
				// Cap reached with tool calls still pending: the router will
				// END this cycle without executing the tools. Flag the
				// truncation and surface any text the model did produce, so
				// callers don't read the empty FinalText as a clean answer.
				s.StoppedAtIterationCap = true
				s.FinalText = pausedText.String() + resp.Message.Text()
			}
			return s, nil
		}
	}

	toolsNode := func(ctx context.Context, s State) (State, error) {
		if cfg.Tools == nil {
			return s, errors.New("agent: tools node reached but Config.Tools is nil")
		}
		if len(s.Messages) == 0 {
			return s, errors.New("agent: tools node reached with empty Messages")
		}
		calls := serverCalls(s)
		if len(calls) == 0 {
			return s, errors.New("agent: tools node reached without pending tool calls")
		}
		if needsApproval == nil {
			results := tool.ExecuteCalls(ctx, cfg.Tools, calls)
			s.Messages = append(s.Messages, tool.AsToolResultMessages(results)...)
			return s, nil
		}
		// Run the approved calls together; answer denied ones in place.
		results := make([]tool.Result, len(calls))
		var run []schema.ToolCall
		var at []int
		for i, c := range calls {
			if !needsApproval(c) {
				run, at = append(run, c), append(at, i)
				continue
			}
			d, decided := s.Approvals[c.ID]
			if !decided {
				if cfg.Approve == nil {
					return s, fmt.Errorf("%w: %s (%s)", ErrApprovalPending, c.Name, c.ID)
				}
				var err error
				if d, err = cfg.Approve(ctx, c); err != nil {
					return s, fmt.Errorf("agent: approve %s: %w", c.Name, err)
				}
				if s.Approvals == nil {
					s.Approvals = map[string]Approval{}
				}
				s.Approvals[c.ID] = d
			}
			if d.Approved {
				run, at = append(run, c), append(at, i)
				continue
			}
			msg := "a person denied this tool call; it did not run"
			if d.Reason != "" {
				msg += ": " + d.Reason
			}
			results[i] = tool.Result{ID: c.ID, Name: c.Name, Err: errors.New(msg)}
		}
		for j, r := range tool.ExecuteCalls(ctx, cfg.Tools, run) {
			results[at[j]] = r
		}
		s.Messages = append(s.Messages, tool.AsToolResultMessages(results)...)
		return s, nil
	}

	// approveNode sits behind an interrupt. A run reaches it only after
	// a Resume, which must have brought a decision for every call.
	approveNode := func(_ context.Context, s State) (State, error) {
		if awaitingDecision(s) {
			return s, ErrApprovalPending
		}
		return s, nil
	}

	// Router: terminate when the model produced no tool calls or
	// when the iteration cap is reached. Otherwise, dispatch.
	router := func(s State) string {
		if s.Iterations >= maxIter {
			return graph.END
		}
		if len(s.Messages) == 0 {
			return graph.END
		}
		if len(serverCalls(s)) > 0 {
			if awaitingDecision(s) {
				return "approve"
			}
			return "tools"
		}
		// No calls, or only client tool calls left for the caller.
		return graph.END
	}

	g := graph.New[State]().
		AddNode("model", modelNode).
		AddEdge(graph.START, "model").
		AddConditionalEdge("model", router)
	// Add the tools node only when a registry is configured; without
	// it the conditional router never returns "tools".
	if cfg.Tools != nil {
		g = g.AddNode("tools", toolsNode).
			AddEdge("tools", "model")
		if needsApproval != nil && cfg.Approve == nil {
			g = g.AddNode("approve", approveNode).
				AddEdge("approve", "tools").
				InterruptBefore("approve")
		}
	}

	// Each model<->tools cycle is two node hops, plus the terminal
	// hop to END. Allow some headroom (3x) so the cap is unambiguous
	// in the runtime's step counter — the soft cap inside the
	// router is what users actually feel.
	r, err := g.Compile()
	if err != nil {
		return nil, err
	}
	r.MaxSteps = maxIter*3 + 4
	return r, nil
}

// Run is the one-shot convenience wrapper. It builds an initial
// State from optional system prompts plus the user input, invokes a
// fresh ReAct runnable, and returns the final assistant text.
//
// For multi-turn chat, mid-run pauses, streaming or checkpointing,
// build the Runnable directly via NewReAct and drive it like any
// other graph.
func Run(ctx context.Context, cfg Config, input string, system ...string) (string, error) {
	r, err := NewReAct(cfg)
	if err != nil {
		return "", err
	}
	msgs := make([]schema.Message, 0, 1+len(system))
	for _, s := range system {
		if s == "" {
			continue
		}
		msgs = append(msgs, schema.SystemMessage(s))
	}
	msgs = append(msgs, schema.UserMessage(input))
	final, err := r.Invoke(ctx, State{Messages: msgs})
	if err != nil {
		return final.FinalText, err
	}
	if final.StoppedAtIterationCap {
		return final.FinalText, ErrMaxIterations
	}
	if final.StoppedAtBudget {
		return final.FinalText, ErrTokenBudget
	}
	if len(final.PendingToolCalls()) > 0 {
		return final.FinalText, ErrClientToolCalls
	}
	return final.FinalText, nil
}

// streamCall runs one model call as a stream, passing each event to
// onEvent, and assembles the reply.
func streamCall(ctx context.Context, p provider.Provider, req provider.Request, onEvent func(provider.Event)) (*provider.Response, error) {
	r, err := p.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	return provider.CollectStream(ctx, teeStream{r, onEvent})
}

type teeStream struct {
	provider.StreamReader
	onEvent func(provider.Event)
}

func (t teeStream) Recv(ctx context.Context) (provider.Event, error) {
	ev, err := t.StreamReader.Recv(ctx)
	if err == nil {
		t.onEvent(ev)
	}
	return ev, err
}

// sameMessages reports whether a and b hold the same messages, by
// position and content.
func sameMessages(a, b []schema.Message) bool {
	if len(a) != len(b) {
		return false
	}
	return messagesDigest(a) == messagesDigest(b)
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
