package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
)

func addCall(id string) schema.Message {
	return schema.Message{
		Role:      schema.RoleAssistant,
		ToolCalls: []schema.ToolCall{{ID: id, Name: "add", Arguments: json.RawMessage(`{"a":1,"b":2}`)}},
	}
}

func TestReAct_UsageAndTokenBudget(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{Plan: []schema.Message{addCall("c1"), addCall("c2"), schema.AssistantMessage("done")}}
	// Each call reports 15 tokens; a budget of 20 allows two calls.
	text, err := Run(context.Background(), Config{Provider: p, Model: "m", Tools: toolsRegistry(t), TokenBudget: 20}, "go")
	if !errors.Is(err, ErrTokenBudget) {
		t.Fatalf("err = %v, text %q", err, text)
	}
	if n := p.calls.Load(); n != 2 {
		t.Fatalf("model calls = %d, want 2", n)
	}

	p = &scriptedProvider{Plan: []schema.Message{addCall("c1"), schema.AssistantMessage("done")}}
	r, _ := NewReAct(Config{Provider: p, Model: "m", Tools: toolsRegistry(t)})
	final, err := r.Invoke(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}})
	if err != nil || final.Usage.Total() != 30 || final.StoppedAtBudget {
		t.Fatalf("usage %+v stopped %v err %v", final.Usage, final.StoppedAtBudget, err)
	}
	if _, err := NewReAct(Config{Provider: p, Model: "m", TokenBudget: -1}); err == nil {
		t.Fatal("negative budget must fail")
	}
}

func TestReAct_Compact(t *testing.T) {
	t.Parallel()
	rec := &recordingProvider{next: schema.AssistantMessage("ok")}
	var seen int
	window := compact.Func(func(ctx context.Context, msgs []schema.Message) ([]schema.Message, error) {
		seen = len(msgs)
		return compact.Window(1).Compact(ctx, msgs)
	})
	r, err := NewReAct(Config{Provider: rec, Model: "m", Compact: window})
	if err != nil {
		t.Fatal(err)
	}
	history := []schema.Message{
		schema.SystemMessage("sys"),
		schema.UserMessage("one"), schema.AssistantMessage("a1"),
		schema.UserMessage("two"),
	}
	final, err := r.Invoke(context.Background(), State{Messages: history})
	if err != nil {
		t.Fatal(err)
	}
	if seen != 4 || final.Compactions != 1 {
		t.Fatalf("seen %d compactions %d", seen, final.Compactions)
	}
	if got := len(rec.lastReq.Messages); got != 2 || rec.lastReq.Messages[1].Text() != "two" {
		t.Fatalf("model saw %d messages: %+v", got, rec.lastReq.Messages)
	}

	failing := compact.Func(func(context.Context, []schema.Message) ([]schema.Message, error) { return nil, errors.New("nope") })
	r, _ = NewReAct(Config{Provider: rec, Model: "m", Compact: failing})
	if _, err := r.Invoke(context.Background(), State{Messages: history}); err == nil || !strings.Contains(err.Error(), "compact") {
		t.Fatalf("compactor error: %v", err)
	}
}

func TestReAct_ApproveSynchronously(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{Plan: []schema.Message{
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "ok", Name: "add", Arguments: json.RawMessage(`{"a":1,"b":2}`)},
			{ID: "no", Name: "add", Arguments: json.RawMessage(`{"a":5,"b":5}`)},
		}},
		schema.AssistantMessage("done"),
	}}
	var asked []string
	r, err := NewReAct(Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
		Approve: func(_ context.Context, c schema.ToolCall) (Approval, error) {
			asked = append(asked, c.ID)
			return Approval{Approved: c.ID == "ok", Reason: "too big"}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ",") != "ok,no" {
		t.Fatalf("asked %v", asked)
	}
	results := final.Messages[2:4]
	if results[0].ToolCallID != "ok" || !strings.Contains(results[0].Text(), `"sum":3`) {
		t.Fatalf("approved result: %+v", results[0])
	}
	if results[1].ToolCallID != "no" || !strings.Contains(results[1].Text(), "denied") || !strings.Contains(results[1].Text(), "too big") {
		t.Fatalf("denied result: %+v", results[1])
	}
	if !final.Approvals["ok"].Approved || final.Approvals["no"].Approved {
		t.Fatalf("approvals recorded: %+v", final.Approvals)
	}
}

func TestReAct_ApprovalPauseWithoutCheckpointer(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{Plan: []schema.Message{addCall("c1"), schema.AssistantMessage("done")}}
	cfg := Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
		NeedsApproval: func(c schema.ToolCall) bool { return c.Name == "add" }}
	r, err := NewReAct(cfg)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := r.Invoke(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}})
	if !errors.Is(err, graph.ErrInterrupted) {
		t.Fatalf("want interrupt, got %v", err)
	}
	pending := paused.PendingToolCalls()
	if len(pending) != 1 || pending[0].ID != "c1" {
		t.Fatalf("pending: %+v", pending)
	}
	// Re-invoking without a decision pauses again, without a model call.
	again, err := r.Invoke(context.Background(), paused)
	if !errors.Is(err, graph.ErrInterrupted) || p.calls.Load() != 1 {
		t.Fatalf("second pause: %v, calls %d", err, p.calls.Load())
	}
	again.Approvals = map[string]Approval{"c1": {Approved: true}}
	final, err := r.Invoke(context.Background(), again)
	if err != nil {
		t.Fatal(err)
	}
	if final.FinalText != "done" || p.calls.Load() != 2 {
		t.Fatalf("final %q calls %d", final.FinalText, p.calls.Load())
	}
	if !strings.Contains(final.Messages[2].Text(), `"sum":3`) {
		t.Fatalf("tool did not run: %+v", final.Messages[2])
	}
}

func TestReAct_ApprovalPauseWithCheckpointer(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{Plan: []schema.Message{addCall("c1"), schema.AssistantMessage("done")}}
	r, err := NewReAct(Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
		NeedsApproval: func(schema.ToolCall) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	ckpt := graph.NewMemoryCheckpointer[State]()
	opts := graph.RunOptions[State]{RunID: "run-1", Checkpointer: ckpt}
	_, err = r.InvokeWith(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}}, opts)
	if !errors.Is(err, graph.ErrInterrupted) {
		t.Fatalf("want interrupt, got %v", err)
	}
	ck, ok, err := ckpt.Load(context.Background(), "run-1")
	if err != nil || !ok {
		t.Fatalf("load: %v %v", ok, err)
	}

	// Resuming without a decision fails instead of running the tool.
	if _, rerr := r.Resume(context.Background(), opts); !errors.Is(rerr, ErrApprovalPending) {
		t.Fatalf("resume without decision: %v", rerr)
	}

	decided := ck.State
	decided.Approvals = map[string]Approval{"c1": {Approved: false, Reason: "not today"}}
	opts.OverrideState = &decided
	final, err := r.Resume(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if final.FinalText != "done" || !strings.Contains(final.Messages[2].Text(), "not today") {
		t.Fatalf("final %q, tool message %+v", final.FinalText, final.Messages[2])
	}
}

func TestConfig_ApprovalRequiresTools(t *testing.T) {
	t.Parallel()
	if _, err := NewReAct(Config{Provider: &scriptedProvider{}, Model: "m",
		NeedsApproval: func(schema.ToolCall) bool { return true }}); err == nil {
		t.Fatal("NeedsApproval without Tools must fail")
	}
}

func TestReAct_ClientTools(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{Plan: []schema.Message{
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "s1", Name: "add", Arguments: json.RawMessage(`{"a":2,"b":2}`)},
			{ID: "u1", Name: "confirm", Arguments: json.RawMessage(`{"question":"ok?"}`)},
		}},
		schema.AssistantMessage("done"),
	}}
	cfg := Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
		ClientTools: []schema.ToolDef{{Name: "confirm", Schema: json.RawMessage(`{"type":"object"}`)}}}
	if _, err := Run(context.Background(), cfg, "go"); !errors.Is(err, ErrClientToolCalls) {
		t.Fatalf("Run: %v", err)
	}

	p.calls.Store(0)
	r, err := NewReAct(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := r.Invoke(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}})
	if err != nil {
		t.Fatal(err)
	}
	pending := stopped.PendingToolCalls()
	if len(pending) != 1 || pending[0].ID != "u1" {
		t.Fatalf("pending: %+v", pending)
	}
	if !strings.Contains(stopped.Messages[len(stopped.Messages)-1].Text(), `"sum":4`) {
		t.Fatal("the server tool should have run")
	}
	stopped.Messages = append(stopped.Messages, schema.ToolResultMessage("u1", "yes"))
	final, err := r.Invoke(context.Background(), stopped)
	if err != nil || final.FinalText != "done" {
		t.Fatalf("continue: %q %v", final.FinalText, err)
	}

	for _, bad := range [][]schema.ToolDef{{{Name: "add"}}, {{Name: ""}}, {{Name: "x"}, {Name: "x"}}} {
		if _, err := NewReAct(Config{Provider: p, Model: "m", Tools: toolsRegistry(t), ClientTools: bad}); err == nil {
			t.Errorf("client tools %+v must be rejected", bad)
		}
	}
}

func TestReAct_OnStream(t *testing.T) {
	t.Parallel()
	p := testprovider.New(testprovider.Responses("hello there"))
	var deltas strings.Builder
	var types []provider.EventType
	text, err := Run(context.Background(), Config{Provider: p, Model: "m",
		OnStream: func(ev provider.Event) {
			types = append(types, ev.Type)
			deltas.WriteString(ev.ContentDelta)
		}}, "hi")
	if err != nil || text != "hello there" {
		t.Fatalf("Run: %q %v", text, err)
	}
	if deltas.String() != "hello there" || types[0] != provider.EventMessageStart || types[len(types)-1] != provider.EventMessageStop {
		t.Fatalf("events %v deltas %q", types, deltas.String())
	}
}
