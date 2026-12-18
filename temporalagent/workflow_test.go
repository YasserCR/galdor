package temporalagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
	"github.com/YasserCR/galdor/temporalagent"
)

// scripted replays canned replies, or fails with err.
type scripted struct {
	mu    sync.Mutex
	plan  []schema.Message
	err   error
	calls int
	reqs  []provider.Request
}

func (*scripted) Name() string { return "scripted" }
func (*scripted) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true}
}
func (*scripted) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}
func (p *scripted) Generate(_ context.Context, req provider.Request) (*provider.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.reqs = append(p.reqs, req)
	if p.err != nil {
		return nil, p.err
	}
	if len(p.plan) == 0 {
		return nil, errors.New("plan exhausted")
	}
	m := p.plan[0]
	p.plan = p.plan[1:]
	return &provider.Response{Message: m, Usage: schema.Usage{InputTokens: 10, OutputTokens: 5}}, nil
}

func calls(cs ...schema.ToolCall) schema.Message {
	return schema.Message{Role: schema.RoleAssistant, ToolCalls: cs}
}

func refund(id string, amount int) schema.ToolCall {
	b, _ := json.Marshal(map[string]int{"amount": amount})
	return schema.ToolCall{ID: id, Name: "refund", Arguments: b}
}

func registry(t *testing.T) *tool.Registry {
	t.Helper()
	type in struct {
		Amount int `json:"amount"`
	}
	type out struct {
		Refunded int `json:"refunded"`
	}
	refundTool := tool.MustNewTool("refund", "Refund an amount", func(_ context.Context, i in) (out, error) {
		if i.Amount > 1000 {
			return out{}, errors.New("over the limit")
		}
		return out{Refunded: i.Amount}, nil
	})
	reg, err := tool.NewRegistry(refundTool)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func env(t *testing.T, p provider.Provider, cfg temporalagent.ActivitiesConfig) *testsuite.TestWorkflowEnvironment {
	t.Helper()
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	cfg.Provider = p
	if cfg.Tools == nil {
		cfg.Tools = registry(t)
	}
	acts, err := temporalagent.NewActivities(cfg)
	if err != nil {
		t.Fatal(err)
	}
	temporalagent.Register(e, acts, temporalagent.WorkflowOptions{})
	return e
}

func result(t *testing.T, e *testsuite.TestWorkflowEnvironment) temporalagent.Result {
	t.Helper()
	if !e.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := e.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	var r temporalagent.Result
	if err := e.GetWorkflowResult(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func input(text string) temporalagent.Input {
	return temporalagent.Input{Model: "m", Messages: []schema.Message{schema.UserMessage(text)}}
}

func TestWorkflow_ToolLoop(t *testing.T) {
	p := &scripted{plan: []schema.Message{calls(refund("a", 30), refund("b", 5000)), schema.AssistantMessage("Refunded 30.")}}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	e.ExecuteWorkflow(temporalagent.WorkflowName, input("refund"))
	r := result(t, e)
	if r.FinalText != "Refunded 30." || r.Iterations != 2 || r.Usage.Total() != 30 {
		t.Fatalf("result %+v", r)
	}
	if got := r.Messages[2]; got.ToolCallID != "a" || !strings.Contains(got.Text(), `"refunded":30`) {
		t.Fatalf("first result %+v", got)
	}
	if got := r.Messages[3]; got.ToolCallID != "b" || !strings.Contains(got.Text(), "over the limit") {
		t.Fatalf("tool error should reach the model: %+v", got)
	}
	if len(p.reqs[0].Tools) != 1 || p.reqs[0].ToolChoice != provider.ToolChoiceAuto {
		t.Fatalf("tools not attached on the worker: %+v", p.reqs[0])
	}
}

func TestWorkflow_Approval(t *testing.T) {
	p := &scripted{plan: []schema.Message{calls(refund("a", 30), refund("b", 40)), schema.AssistantMessage("done")}}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	var rejected error
	var snap temporalagent.Snapshot
	e.RegisterDelayedCallback(func() {
		v, err := e.QueryWorkflow(temporalagent.StateQuery)
		if err != nil {
			t.Error(err)
			return
		}
		if err := v.Get(&snap); err != nil {
			t.Error(err)
		}
		e.UpdateWorkflow(temporalagent.ApproveUpdate, "u0", &testsuite.TestUpdateCallback{OnReject: func(err error) { rejected = err }},
			"nope", agent.Approval{Approved: true})
		e.UpdateWorkflow(temporalagent.ApproveUpdate, "u1", &testsuite.TestUpdateCallback{}, "a", agent.Approval{Approved: true})
		e.UpdateWorkflow(temporalagent.ApproveUpdate, "u2", &testsuite.TestUpdateCallback{}, "b", agent.Approval{Reason: "duplicate"})
	}, time.Minute)
	in := input("refund")
	in.ApprovalTools = []string{"refund"}
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	r := result(t, e)
	if len(snap.AwaitingApproval) != 2 {
		t.Fatalf("snapshot %+v", snap)
	}
	if rejected == nil || !strings.Contains(rejected.Error(), "waiting for approval") {
		t.Fatalf("an unknown call ID must be rejected: %v", rejected)
	}
	if !strings.Contains(r.Messages[2].Text(), `"refunded":30`) || !strings.Contains(r.Messages[3].Text(), "denied") || !strings.Contains(r.Messages[3].Text(), "duplicate") {
		t.Fatalf("results %+v", r.Messages[2:4])
	}
}

func TestWorkflow_NonRetryableModelError(t *testing.T) {
	p := &scripted{err: &provider.AuthError{APIError: &provider.APIError{Kind: provider.ErrAuth, StatusCode: 401, Message: "bad key"}}}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	e.ExecuteWorkflow(temporalagent.WorkflowName, input("hi"))
	err := e.GetWorkflowError()
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) || appErr.Type() != temporalagent.ErrTypeModel {
		t.Fatalf("want %s, got %v", temporalagent.ErrTypeModel, err)
	}
	if p.calls != 1 {
		t.Fatalf("auth failures must not be retried: %d calls", p.calls)
	}
}

func TestWorkflow_RetriesTransientError(t *testing.T) {
	flaky := &flakyProvider{scripted: scripted{plan: []schema.Message{schema.AssistantMessage("ok")}}}
	e := env(t, flaky, temporalagent.ActivitiesConfig{})
	e.ExecuteWorkflow(temporalagent.WorkflowName, input("hi"))
	if r := result(t, e); r.FinalText != "ok" || flaky.calls != 2 {
		t.Fatalf("result %+v after %d calls", r, flaky.calls)
	}
}

type flakyProvider struct {
	scripted
	failed bool
}

func (p *flakyProvider) Generate(ctx context.Context, req provider.Request) (*provider.Response, error) {
	if !p.failed {
		p.failed = true
		p.calls++
		return nil, &provider.TransientError{APIError: &provider.APIError{Kind: provider.ErrServer, StatusCode: 503}}
	}
	return p.scripted.Generate(ctx, req)
}

func TestWorkflow_BudgetAndIterationCap(t *testing.T) {
	p := &scripted{plan: []schema.Message{calls(refund("a", 1)), calls(refund("b", 1)), calls(refund("c", 1))}}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	in := input("go")
	in.TokenBudget = 20
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	if r := result(t, e); !r.StoppedAtBudget || p.calls != 2 {
		t.Fatalf("budget: %+v, %d calls", r, p.calls)
	}

	p = &scripted{plan: []schema.Message{calls(refund("a", 1)), calls(refund("b", 1))}}
	e = env(t, p, temporalagent.ActivitiesConfig{})
	in = input("go")
	in.MaxIterations = 2
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	if r := result(t, e); !r.StoppedAtIterationCap || r.Iterations != 2 {
		t.Fatalf("cap: %+v", r)
	}
}

func TestWorkflow_Compact(t *testing.T) {
	p := &scripted{plan: []schema.Message{schema.AssistantMessage("ok")}}
	e := env(t, p, temporalagent.ActivitiesConfig{Compact: compact.Window(1)})
	in := temporalagent.Input{Model: "m", Compact: true, Messages: []schema.Message{
		schema.UserMessage("old"), schema.AssistantMessage("old answer"), schema.UserMessage("new"),
	}}
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	result(t, e)
	if got := p.reqs[0].Messages; len(got) != 1 || got[0].Text() != "new" {
		t.Fatalf("model saw %+v", got)
	}
}

func TestWorkflow_ContinueAsNew(t *testing.T) {
	p := &scripted{plan: []schema.Message{calls(refund("a", 1))}}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	e.SetContinueAsNewSuggested(true)
	e.ExecuteWorkflow(temporalagent.WorkflowName, input("go"))
	err := e.GetWorkflowError()
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "continue as new") {
		t.Fatalf("want continue-as-new, got %v", err)
	}
}

func TestNewActivities_RequiresProvider(t *testing.T) {
	if _, err := temporalagent.NewActivities(temporalagent.ActivitiesConfig{}); err == nil {
		t.Fatal("missing provider must fail")
	}
}

// ForceToolUse forces the first model turn only: once a tool has run,
// the model is free to answer.
func TestWorkflow_ForceToolUseForcesTheFirstTurnOnly(t *testing.T) {
	p := &scripted{plan: []schema.Message{calls(refund("a", 30)), schema.AssistantMessage("Refunded 30.")}}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	in := input("refund")
	in.ForceToolUse = true
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	if r := result(t, e); r.FinalText != "Refunded 30." {
		t.Fatalf("result %+v", r)
	}
	if len(p.reqs) != 2 || p.reqs[0].ToolChoice != provider.ToolChoiceRequired || p.reqs[1].ToolChoice != provider.ToolChoiceAuto {
		t.Errorf("tool choices = %v, %v", p.reqs[0].ToolChoice, p.reqs[len(p.reqs)-1].ToolChoice)
	}
}

// pausing replays replies with their stop reasons.
type pausing struct {
	scripted
	stops []schema.StopReason
}

func (p *pausing) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true, ProviderTools: true}
}

func (p *pausing) Generate(ctx context.Context, req provider.Request) (*provider.Response, error) {
	resp, err := p.scripted.Generate(ctx, req)
	if err == nil {
		resp.StopReason = p.stops[p.calls-1]
	}
	return resp, err
}

func searchReply(text, id string) schema.Message {
	return schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: id, Kind: schema.ProviderToolWebSearch, Name: "web_search",
			Input: json.RawMessage(`{"query":"go"}`), Raw: json.RawMessage(`{"type":"server_tool_use"}`)}),
		schema.ProviderToolResultPart(schema.ProviderToolContent{ID: id, Kind: schema.ProviderToolWebSearch, Name: "web_search",
			Sources: []schema.Source{{URL: "https://go.dev"}}}),
		{Type: schema.ContentTypeText, Text: text, Grounding: &schema.Grounding{Citations: []schema.Citation{{URL: "https://go.dev", Start: 0, End: 2}}}},
	}}
}

// Provider tools reach every model call, a paused turn is resumed, and
// the provider tool parts come through the workflow unchanged.
func TestWorkflow_ProviderToolsAndPausedTurn(t *testing.T) {
	p := &pausing{
		scripted: scripted{plan: []schema.Message{searchReply("Go 1.27 ", "s1"), searchReply("is out.", "s2")}},
		stops:    []schema.StopReason{schema.StopReasonPauseTurn, schema.StopReasonEndTurn},
	}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	in := input("latest go?")
	in.ProviderTools = []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	r := result(t, e)
	if r.FinalText != "Go 1.27 is out." || r.Iterations != 2 || r.StoppedAtIterationCap {
		t.Fatalf("result %+v", r)
	}
	for i, q := range p.reqs {
		if len(q.ProviderTools) != 1 {
			t.Errorf("request %d provider tools = %v", i, q.ProviderTools)
		}
	}
	if got := p.reqs[1].Messages[1]; !reflect.DeepEqual(got, searchReply("Go 1.27 ", "s1")) {
		t.Errorf("paused reply sent back as %+v", got)
	}
}

func TestWorkflow_PausedTurnStopsAtTheIterationCap(t *testing.T) {
	p := &pausing{
		scripted: scripted{plan: []schema.Message{searchReply("one ", "s1"), searchReply("two ", "s2")}},
		stops:    []schema.StopReason{schema.StopReasonPauseTurn, schema.StopReasonPauseTurn},
	}
	e := env(t, p, temporalagent.ActivitiesConfig{})
	in := input("q")
	in.MaxIterations = 2
	in.ProviderTools = []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	e.ExecuteWorkflow(temporalagent.WorkflowName, in)
	if r := result(t, e); !r.StoppedAtIterationCap || r.FinalText != "one two " || p.calls != 2 {
		t.Fatalf("result %+v calls %d", r, p.calls)
	}
}
