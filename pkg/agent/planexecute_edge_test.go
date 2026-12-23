package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
)

// roleProvider records the model of every request and answers with a
// fixed reply, so tests can tell which role each call was routed to.
type roleProvider struct {
	name   string
	reply  string
	models []string
}

func (r *roleProvider) Name() string { return r.name }
func (*roleProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true}
}
func (*roleProvider) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}
func (r *roleProvider) Generate(_ context.Context, req provider.Request) (*provider.Response, error) {
	r.models = append(r.models, req.Model)
	return &provider.Response{Message: schema.AssistantMessage(r.reply), StopReason: schema.StopReasonEndTurn}, nil
}

func TestPlanAndExecute_RoleOverrides(t *testing.T) {
	t.Parallel()
	planner := &roleProvider{name: "planner", reply: `["only step"]`}
	executor := &roleProvider{name: "executor", reply: "step done"}
	replanner := &roleProvider{name: "replanner", reply: `{"plan": [], "final": "answer"}`}

	// No shared Provider or Model: every role is overridden.
	final, err := RunPlanAndExecute(context.Background(), PlanExecuteConfig{
		PlannerProvider:   planner,
		ExecutorProvider:  executor,
		ReplannerProvider: replanner,
		PlannerModel:      "plan-model",
		ExecutorModel:     "exec-model",
		ReplannerModel:    "replan-model",
	}, "question")
	if err != nil {
		t.Fatal(err)
	}
	if final != "answer" {
		t.Errorf("final = %q, want answer", final)
	}
	for _, tc := range []struct {
		p    *roleProvider
		want string
	}{{planner, "plan-model"}, {executor, "exec-model"}, {replanner, "replan-model"}} {
		if len(tc.p.models) != 1 || tc.p.models[0] != tc.want {
			t.Errorf("%s saw models %v, want [%s]", tc.p.name, tc.p.models, tc.want)
		}
	}
}

func TestPlanAndExecute_RoleOverridesRequireEveryRole(t *testing.T) {
	t.Parallel()
	p := &roleProvider{name: "p"}
	if _, err := NewPlanAndExecute(PlanExecuteConfig{PlannerProvider: p, ExecutorProvider: p, Model: "m"}); err == nil {
		t.Error("a missing ReplannerProvider without a shared Provider must be rejected")
	}
	if _, err := NewPlanAndExecute(PlanExecuteConfig{Provider: p, PlannerModel: "a", ExecutorModel: "b"}); err == nil {
		t.Error("a missing ReplannerModel without a shared Model must be rejected")
	}
	if _, err := RunPlanAndExecute(context.Background(), PlanExecuteConfig{Model: "m"}, "x"); err == nil {
		t.Error("RunPlanAndExecute must surface the configuration error")
	}
}

func TestPlanAndExecute_EmptyInputRejected(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{}
	_, err := RunPlanAndExecute(context.Background(), PlanExecuteConfig{Provider: p, Model: "m"}, "")
	if err == nil || !strings.Contains(err.Error(), "Input is empty") {
		t.Fatalf("err = %v, want the empty-input error", err)
	}
	if n := p.calls.Load(); n != 0 {
		t.Errorf("provider calls = %d, want 0", n)
	}
}

func TestPlanAndExecute_ProviderAndParseErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("upstream down")
	cases := []struct {
		name    string
		opts    []testprovider.Option
		wantIs  error
		wantMsg string
	}{
		{
			name:    "planner call fails",
			opts:    []testprovider.Option{testprovider.Errors(boom)},
			wantIs:  boom,
			wantMsg: "agent: planner:",
		},
		{
			name:    "planner output is empty",
			opts:    []testprovider.Option{testprovider.Responses("   ")},
			wantMsg: "empty planner response",
		},
		{
			name:    "planner output is not a list",
			opts:    []testprovider.Option{testprovider.Responses(`{"steps": 1}`)},
			wantMsg: "not a JSON array of strings",
		},
		{
			name:    "replanner call fails",
			opts:    []testprovider.Option{testprovider.Responses(`["s"]`, "did s"), testprovider.Errors(boom)},
			wantIs:  boom,
			wantMsg: "agent: replanner:",
		},
		{
			name:    "replanner output is empty",
			opts:    []testprovider.Option{testprovider.Responses(`["s"]`, "did s", "")},
			wantMsg: "empty replanner response",
		},
		{
			name:    "replanner output is not an object",
			opts:    []testprovider.Option{testprovider.Responses(`["s"]`, "did s", `{"plan": "s"}`)},
			wantMsg: "not a JSON {plan,final} object",
		},
		{
			name:    "executor call fails",
			opts:    []testprovider.Option{testprovider.Responses(`["fetch"]`), testprovider.Errors(boom)},
			wantIs:  boom,
			wantMsg: `agent: execute step "fetch"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := testprovider.New(tc.opts...)
			_, err := RunPlanAndExecute(context.Background(), PlanExecuteConfig{Provider: p, Model: "m"}, "q")
			if err == nil {
				t.Fatal("want an error")
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("err = %v, want errors.Is %v", err, tc.wantIs)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("err = %q, want it to contain %q", err, tc.wantMsg)
			}
		})
	}
}

func TestStripFences(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"no fences", "no fences"},
		{"```json\n[\"a\"]\n```", "[\"a\"]\n"},
		{"```[\"a\"]```", `["a"]`},
		{"  ```\n{}\n```  ", "{}\n"},
	}
	for _, tc := range cases {
		if got := stripFences(tc.in); got != tc.want {
			t.Errorf("stripFences(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	plan, err := parsePlan("```[\"one\", \"two\"]```")
	if err != nil || len(plan) != 2 || plan[1] != "two" {
		t.Errorf("parsePlan on a one-line fence = %v, %v", plan, err)
	}
}

func TestBuildReplannerPayload(t *testing.T) {
	t.Parallel()
	empty := buildReplannerPayload(PlanExecuteState{Input: "the request"})
	want := "Original request:\nthe request\n\nSteps already completed:\n  (none)\n\nRemaining plan:\n  (none)\n"
	if empty != want {
		t.Errorf("payload =\n%q\nwant\n%q", empty, want)
	}

	full := buildReplannerPayload(PlanExecuteState{
		Input: "r",
		Past:  []StepRecord{{Step: "a", Result: "ra"}},
		Plan:  []string{"b", "c"},
	})
	for _, frag := range []string{"  1. a -> ra\n", "  1. b\n", "  2. c\n"} {
		if !strings.Contains(full, frag) {
			t.Errorf("payload %q missing %q", full, frag)
		}
	}
}
