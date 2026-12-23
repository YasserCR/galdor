package council

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/testprovider"
)

func echoWorker(name string) Worker {
	return Worker{Name: name, Description: "echoes", Run: func(_ context.Context, task string) (string, error) { return task, nil }}
}

func TestParseSupervisorDecision(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		want    supervisorDecision
		wantErr string
	}{
		{name: "delegation", raw: `{"worker":"a","task":"t"}`, want: supervisorDecision{Worker: "a", Task: "t"}},
		{name: "final", raw: `{"final":"done"}`, want: supervisorDecision{Final: "done"}},
		{name: "leading prose", raw: `Sure! Here you go: {"final":"done"}`, want: supervisorDecision{Final: "done"}},
		{name: "trailing prose", raw: `{"worker":"a","task":"t"} Hope this helps.`, want: supervisorDecision{Worker: "a", Task: "t"}},
		{name: "fenced with language", raw: "```json\n{\"final\":\"done\"}\n```", want: supervisorDecision{Final: "done"}},
		{name: "fenced on one line", raw: "```{\"final\":\"done\"}```", want: supervisorDecision{Final: "done"}},
		{name: "empty", raw: "", wantErr: "empty supervisor response"},
		{name: "whitespace only", raw: " \n\t ", wantErr: "empty supervisor response"},
		{name: "empty fence", raw: "```json\n```", wantErr: "empty supervisor response"},
		{name: "not JSON", raw: "I think the math worker should go next.", wantErr: "not a JSON {worker,task,final} object"},
		{name: "task without worker", raw: `{"task":"orphan"}`, wantErr: "neither a delegation nor a final answer"},
		{name: "empty final", raw: `{"final":""}`, wantErr: "neither a delegation nor a final answer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseSupervisorDecision(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSupervisor_UnparseableDecisionHaltsRun(t *testing.T) {
	t.Parallel()
	p := testprovider.New(testprovider.Responses("let me think about it"))
	r, err := NewSupervisor(SupervisorConfig{Provider: p, Model: "x", Workers: []Worker{echoWorker("w")}})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), SupervisorState{Input: "hi"})
	if err == nil || !strings.Contains(err.Error(), "council: supervisor decision") {
		t.Fatalf("err = %v, want a supervisor-decision error", err)
	}
	if final.Next != "" || len(final.History) != 0 {
		t.Errorf("state = %+v, want no delegation", final)
	}
}

func TestSupervisor_ProviderErrorIsWrapped(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("upstream unavailable")
	p := testprovider.New(testprovider.Errors(unavailable))
	out, err := RunSupervisor(context.Background(), SupervisorConfig{
		Provider: p, Model: "x", Workers: []Worker{echoWorker("w")},
	}, "hi")
	if !errors.Is(err, unavailable) {
		t.Fatalf("err = %v, want the provider error", err)
	}
	if !strings.Contains(err.Error(), "council: supervisor LLM") {
		t.Errorf("err = %q, want the supervisor-LLM context", err)
	}
	if out != "" {
		t.Errorf("final = %q, want empty", out)
	}
}

func TestSupervisor_WorkerErrorHaltsRun(t *testing.T) {
	t.Parallel()
	broken := errors.New("worker broke")
	p := testprovider.New(testprovider.Responses(`{"worker":"flaky","task":"try"}`, `{"final":"unreachable"}`))
	r, err := NewSupervisor(SupervisorConfig{
		Provider: p, Model: "x",
		Workers: []Worker{{Name: "flaky", Run: func(context.Context, string) (string, error) { return "", broken }}},
	})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), SupervisorState{Input: "hi"})
	if !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the worker error", err)
	}
	if !strings.Contains(err.Error(), `council: worker "flaky"`) {
		t.Errorf("err = %q, want it to name the worker", err)
	}
	if len(final.History) != 0 {
		t.Errorf("History = %+v, want no record of the failed invocation", final.History)
	}
	if p.Remaining() != 1 {
		t.Errorf("supervisor was consulted again after the worker failed (remaining script = %d)", p.Remaining())
	}
}

func TestRunSupervisor_InvalidConfig(t *testing.T) {
	t.Parallel()
	out, err := RunSupervisor(context.Background(), SupervisorConfig{Model: "x", Workers: []Worker{echoWorker("w")}}, "hi")
	if err == nil || !strings.Contains(err.Error(), "Provider is required") {
		t.Fatalf("err = %v, want the missing-provider error", err)
	}
	if out != "" {
		t.Errorf("final = %q, want empty", out)
	}
}
