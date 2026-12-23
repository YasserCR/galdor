package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/YasserCR/galdor/internal/jsonschema"
	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/guardrail"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
	"github.com/YasserCR/galdor/pkg/tool"
)

func TestState_PendingToolCalls(t *testing.T) {
	t.Parallel()
	call := func(ids ...string) schema.Message {
		m := schema.Message{Role: schema.RoleAssistant}
		for _, id := range ids {
			m.ToolCalls = append(m.ToolCalls, schema.ToolCall{ID: id, Name: "add"})
		}
		return m
	}
	cases := []struct {
		name string
		msgs []schema.Message
		want []string
	}{
		{"no messages", nil, nil},
		{"only tool results", []schema.Message{schema.ToolResultMessage("x", "r")}, nil},
		{"last turn is user", []schema.Message{call("a"), schema.UserMessage("hi")}, nil},
		{"last assistant without calls", []schema.Message{schema.AssistantMessage("done")}, nil},
		{"all unanswered", []schema.Message{call("a", "b")}, []string{"a", "b"}},
		{"partly answered", []schema.Message{call("a", "b"), schema.ToolResultMessage("a", "r")}, []string{"b"}},
		{"all answered", []schema.Message{call("a"), schema.ToolResultMessage("a", "r")}, nil},
	}
	for _, tc := range cases {
		got := State{Messages: tc.msgs}.PendingToolCalls()
		var ids []string
		for _, c := range got {
			ids = append(ids, c.ID)
		}
		if strings.Join(ids, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: pending = %v, want %v", tc.name, ids, tc.want)
		}
	}
}

func TestMessagesDigest(t *testing.T) {
	t.Parallel()
	a := []schema.Message{schema.UserMessage("one")}
	b := []schema.Message{schema.UserMessage("two")}
	da, db := messagesDigest(a), messagesDigest(b)
	if len(da) != 64 || da != messagesDigest(a) {
		t.Errorf("digest %q is not a stable sha256 hex string", da)
	}
	if da == db {
		t.Error("different conversations must have different digests")
	}
	// Arguments that are not valid JSON cannot be encoded: the digest is
	// empty, which leaves the watermark trusted as is.
	bad := []schema.Message{{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
		{ID: "c", Name: "add", Arguments: json.RawMessage(`{not json`)},
	}}}
	if got := messagesDigest(bad); got != "" {
		t.Errorf("digest of unencodable messages = %q, want empty", got)
	}
}

func TestToolsRanSinceUser(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		msgs []schema.Message
		want bool
	}{
		{"empty", nil, false},
		{"system only", []schema.Message{schema.SystemMessage("s")}, false},
		{"user last", []schema.Message{schema.ToolResultMessage("a", "r"), schema.UserMessage("u")}, false},
		{"tool after user", []schema.Message{schema.UserMessage("u"), addCall("a"), schema.ToolResultMessage("a", "r")}, true},
	}
	for _, tc := range cases {
		if got := toolsRanSinceUser(tc.msgs); got != tc.want {
			t.Errorf("%s: toolsRanSinceUser = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// badSchemaTool's schema cannot be marshaled to JSON.
type badSchemaTool struct{}

func (badSchemaTool) Name() string        { return "bad" }
func (badSchemaTool) Description() string { return "a tool whose schema cannot be encoded" }
func (badSchemaTool) Schema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Enum: []any{func() {}}}
}
func (badSchemaTool) ExecuteJSON(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("not reached")
}

func TestNewReAct_ToolDefsError(t *testing.T) {
	t.Parallel()
	reg, err := tool.NewRegistry(badSchemaTool{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewReAct(Config{Provider: &scriptedProvider{}, Model: "m", Tools: reg})
	if err == nil || !strings.Contains(err.Error(), "build tool defs") {
		t.Fatalf("err = %v, want a build tool defs error", err)
	}
}

func TestRun_SkipsEmptySystemPromptsAndRejectsBadConfig(t *testing.T) {
	t.Parallel()
	rec := &recordingProvider{next: schema.AssistantMessage("ok")}
	out, err := Run(context.Background(), Config{Provider: rec, Model: "m"}, "hi", "", "be brief")
	if err != nil || out != "ok" {
		t.Fatalf("Run = %q, %v", out, err)
	}
	msgs := rec.lastReq.Messages
	if len(msgs) != 2 || msgs[0].Role != schema.RoleSystem || msgs[0].Text() != "be brief" ||
		msgs[1].Role != schema.RoleUser || msgs[1].Text() != "hi" {
		t.Errorf("messages = %+v, want [system be brief, user hi]", msgs)
	}

	if _, err := Run(context.Background(), Config{Model: "m"}, "hi"); err == nil {
		t.Error("Run with no Provider must fail")
	}
}

func TestReAct_PausedTurnStopsAtTokenBudget(t *testing.T) {
	t.Parallel()
	// Each call reports 15 tokens; a budget of 10 is spent by the first
	// paused reply, so the turn is not continued.
	p := &pausingProvider{
		replies: []schema.Message{searchReply("Searching. ", "s1"), searchReply("never sent", "s2")},
		stops:   []schema.StopReason{schema.StopReasonPauseTurn, schema.StopReasonEndTurn},
	}
	out, err := Run(context.Background(), Config{Provider: p, Model: "m", ProviderTools: webSearch, TokenBudget: 10}, "q")
	if !errors.Is(err, ErrTokenBudget) {
		t.Fatalf("err = %v, want ErrTokenBudget", err)
	}
	if out != "Searching. " {
		t.Errorf("FinalText = %q, want the paused reply's text", out)
	}
	if len(p.reqs) != 1 {
		t.Errorf("model calls = %d, want 1", len(p.reqs))
	}
}

func TestReAct_EmptyStateOverBudgetEndsWithoutModelCall(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{}
	r, err := NewReAct(Config{Provider: p, Model: "m", TokenBudget: 50})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), State{Usage: schema.Usage{InputTokens: 100}})
	if err != nil {
		t.Fatal(err)
	}
	if !final.StoppedAtBudget || p.calls.Load() != 0 {
		t.Errorf("StoppedAtBudget = %v, calls = %d; want true, 0", final.StoppedAtBudget, p.calls.Load())
	}
}

func TestReAct_CompactionAdvancesInputGuardDigest(t *testing.T) {
	t.Parallel()
	var vetted []string
	guard := guardrail.InputGuardFunc{ID: "count", Check: func(_ context.Context, m schema.Message) error {
		vetted = append(vetted, m.Text())
		return nil
	}}
	p := &scriptedProvider{Plan: []schema.Message{schema.AssistantMessage("a2"), schema.AssistantMessage("a3")}}
	r, err := NewReAct(Config{Provider: p, Model: "m", InputGuards: []guardrail.InputGuard{guard}, Compact: compact.Window(1)})
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.Invoke(context.Background(), State{Messages: []schema.Message{
		schema.SystemMessage("sys"),
		schema.UserMessage("one"), schema.AssistantMessage("a1"),
		schema.UserMessage("two"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if first.Compactions != 1 {
		t.Fatalf("Compactions = %d, want 1", first.Compactions)
	}
	if strings.Join(vetted, ",") != "one,two" {
		t.Fatalf("first run vetted %v, want [one two]", vetted)
	}

	// The compacted history is the vetted prefix: carrying the State on
	// with a new user turn vets only that turn.
	vetted = nil
	next := first
	next.Messages = append(next.Messages, schema.UserMessage("three"))
	if _, err := r.Invoke(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	if strings.Join(vetted, ",") != "three" {
		t.Errorf("second run vetted %v, want only [three]", vetted)
	}
}

func TestReAct_CompactorRewritesWithoutShortening(t *testing.T) {
	t.Parallel()
	rewrite := compact.Func(func(_ context.Context, msgs []schema.Message) ([]schema.Message, error) {
		out := append([]schema.Message(nil), msgs...)
		out[0] = schema.SystemMessage("summary")
		return out, nil
	})
	identity := compact.Func(func(_ context.Context, msgs []schema.Message) ([]schema.Message, error) {
		return append([]schema.Message(nil), msgs...), nil
	})
	for _, tc := range []struct {
		name            string
		c               compact.Compactor
		wantCompactions int
		wantSystem      string
	}{
		{"same length, new content", rewrite, 1, "summary"},
		{"unchanged copy", identity, 0, "original"},
	} {
		rec := &recordingProvider{next: schema.AssistantMessage("ok")}
		r, err := NewReAct(Config{Provider: rec, Model: "m", Compact: tc.c})
		if err != nil {
			t.Fatal(err)
		}
		final, err := r.Invoke(context.Background(), State{Messages: []schema.Message{
			schema.SystemMessage("original"), schema.UserMessage("q"),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if final.Compactions != tc.wantCompactions {
			t.Errorf("%s: Compactions = %d, want %d", tc.name, final.Compactions, tc.wantCompactions)
		}
		if got := rec.lastReq.Messages[0].Text(); got != tc.wantSystem {
			t.Errorf("%s: model saw system %q, want %q", tc.name, got, tc.wantSystem)
		}
	}
}

func TestReAct_StreamOpenErrorFailsRun(t *testing.T) {
	t.Parallel()
	boom := errors.New("stream refused")
	p := testprovider.New(testprovider.Errors(boom))
	var events atomic.Int32
	_, err := Run(context.Background(), Config{Provider: p, Model: "m",
		OnStream: func(provider.Event) { events.Add(1) }}, "hi")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the stream error", err)
	}
	if n := events.Load(); n != 0 {
		t.Errorf("OnStream got %d events, want 0", n)
	}
}

func TestReAct_ApprovalOnlyForSelectedCalls(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{Plan: []schema.Message{
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "small", Name: "add", Arguments: json.RawMessage(`{"a":1,"b":1}`)},
			{ID: "big", Name: "add", Arguments: json.RawMessage(`{"a":100,"b":100}`)},
		}},
		schema.AssistantMessage("done"),
	}}
	var asked []string
	r, err := NewReAct(Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
		NeedsApproval: func(c schema.ToolCall) bool { return c.ID == "big" },
		Approve: func(_ context.Context, c schema.ToolCall) (Approval, error) {
			asked = append(asked, c.ID)
			return Approval{Approved: true}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ",") != "big" {
		t.Errorf("asked about %v, want only [big]", asked)
	}
	results := final.Messages[2:4]
	if results[0].ToolCallID != "small" || !strings.Contains(results[0].Text(), `"sum":2`) {
		t.Errorf("unselected call result: %+v", results[0])
	}
	if results[1].ToolCallID != "big" || !strings.Contains(results[1].Text(), `"sum":200`) {
		t.Errorf("approved call result: %+v", results[1])
	}
	if _, ok := final.Approvals["small"]; ok {
		t.Error("a call that needs no approval must not get a recorded decision")
	}
}

func TestReAct_ApproveErrorFailsRun(t *testing.T) {
	t.Parallel()
	boom := errors.New("prompt closed")
	p := &scriptedProvider{Plan: []schema.Message{addCall("c1"), schema.AssistantMessage("done")}}
	_, err := Run(context.Background(), Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
		Approve: func(context.Context, schema.ToolCall) (Approval, error) { return Approval{}, boom }}, "go")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the Approve error", err)
	}
	if !strings.Contains(err.Error(), "approve add") {
		t.Errorf("err = %q, want it to name the tool", err)
	}
	if n := p.calls.Load(); n != 1 {
		t.Errorf("model calls = %d, want 1 (no further turn after the failure)", n)
	}
}

// A run paused for approval and resumed with a state edited so that no
// call is pending any more fails in the tools node instead of running
// stale calls or calling the model.
func TestReAct_ResumeWithEditedStateWithoutPendingCalls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		edit    func(State) State
		wantMsg string
	}{
		{
			name:    "messages cleared",
			edit:    func(s State) State { s.Messages = nil; return s },
			wantMsg: "empty Messages",
		},
		{
			name: "calls answered by hand",
			edit: func(s State) State {
				s.Messages = append(s.Messages, schema.ToolResultMessage("c1", "3"))
				return s
			},
			wantMsg: "without pending tool calls",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &scriptedProvider{Plan: []schema.Message{addCall("c1"), schema.AssistantMessage("done")}}
			r, err := NewReAct(Config{Provider: p, Model: "m", Tools: toolsRegistry(t),
				NeedsApproval: func(schema.ToolCall) bool { return true }})
			if err != nil {
				t.Fatal(err)
			}
			ckpt := graph.NewMemoryCheckpointer[State]()
			opts := graph.RunOptions[State]{RunID: "run", Checkpointer: ckpt}
			_, err = r.InvokeWith(context.Background(), State{Messages: []schema.Message{schema.UserMessage("go")}}, opts)
			if !errors.Is(err, graph.ErrInterrupted) {
				t.Fatalf("want interrupt, got %v", err)
			}
			ck, ok, err := ckpt.Load(context.Background(), "run")
			if err != nil || !ok {
				t.Fatalf("load: %v %v", ok, err)
			}
			edited := tc.edit(ck.State)
			opts.OverrideState = &edited
			_, err = r.Resume(context.Background(), opts)
			if err == nil || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantMsg)
			}
			if n := p.calls.Load(); n != 1 {
				t.Errorf("model calls = %d, want 1", n)
			}
		})
	}
}
