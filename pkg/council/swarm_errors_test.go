package council

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/YasserCR/galdor/internal/jsonschema"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
	"github.com/YasserCR/galdor/pkg/tool"
)

// recordingProvider replays scripted messages (tool calls included) and
// records every request it receives.
type recordingProvider struct {
	mu       sync.Mutex
	plan     []schema.Message
	requests []provider.Request
}

func (*recordingProvider) Name() string { return "recording" }
func (*recordingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true}
}
func (*recordingProvider) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}

func (p *recordingProvider) Generate(_ context.Context, req provider.Request) (*provider.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	if len(p.plan) == 0 {
		return nil, errors.New("recording: plan exhausted")
	}
	msg := p.plan[0]
	p.plan = p.plan[1:]
	return &provider.Response{Message: msg, StopReason: schema.StopReasonEndTurn}, nil
}

func toolCallMsg(calls ...schema.ToolCall) schema.Message {
	return schema.Message{Role: schema.RoleAssistant, ToolCalls: calls}
}

// toolResultFor returns the text of the tool-result message answering
// callID, or "" if there is none.
func toolResultFor(msgs []schema.Message, callID string) string {
	for _, m := range msgs {
		if m.Role == schema.RoleTool && m.ToolCallID == callID {
			return m.Text()
		}
	}
	return ""
}

func swarmAgent(name string, p provider.Provider) *SwarmAgent {
	return &SwarmAgent{Name: name, Description: "does " + name, Provider: p, Model: "x"}
}

func TestNewSwarm_RejectsInvalidAgents(t *testing.T) {
	t.Parallel()
	p := &scriptedProvider{}
	cases := []struct {
		name   string
		agents []*SwarmAgent
		start  string
		want   string
	}{
		{name: "nil agent", agents: []*SwarmAgent{swarmAgent("a", p), nil}, start: "a", want: "Agents contains nil"},
		{name: "empty name", agents: []*SwarmAgent{swarmAgent("", p)}, start: "a", want: "must match [a-zA-Z0-9_-]+"},
		{name: "START name", agents: []*SwarmAgent{swarmAgent(graph.START, p)}, start: graph.START, want: "is reserved"},
		{name: "END name", agents: []*SwarmAgent{swarmAgent(graph.END, p)}, start: graph.END, want: "is reserved"},
		{name: "trap node name", agents: []*SwarmAgent{swarmAgent(swarmTrapNode, p)}, start: swarmTrapNode, want: "is reserved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewSwarm(SwarmConfig{Agents: tc.agents, Start: tc.start})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestRunSwarm_InvalidConfig(t *testing.T) {
	t.Parallel()
	out, err := RunSwarm(context.Background(), SwarmConfig{}, "hi")
	if err == nil || !strings.Contains(err.Error(), "Agents must be non-empty") {
		t.Fatalf("err = %v, want the empty-agents error", err)
	}
	if out != "" {
		t.Errorf("final = %q, want empty", out)
	}
}

func TestRunSwarm_ProviderErrorIsWrapped(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("upstream unavailable")
	out, err := RunSwarm(context.Background(), SwarmConfig{
		Agents: []*SwarmAgent{swarmAgent("a", testprovider.New(testprovider.Errors(unavailable)))},
		Start:  "a",
	}, "hi")
	if !errors.Is(err, unavailable) {
		t.Fatalf("err = %v, want the provider error", err)
	}
	if !strings.Contains(err.Error(), `council: agent "a" LLM`) {
		t.Errorf("err = %q, want it to name the agent", err)
	}
	if out != "" {
		t.Errorf("final = %q, want empty", out)
	}
}

// unmarshalableSchemaTool is a domain tool whose schema cannot be
// serialized into a tool definition.
type unmarshalableSchemaTool struct{}

func (unmarshalableSchemaTool) Name() string        { return "broken_schema" }
func (unmarshalableSchemaTool) Description() string { return "has a schema JSON cannot encode" }
func (unmarshalableSchemaTool) Schema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Enum: []any{func() {}}}
}
func (unmarshalableSchemaTool) ExecuteJSON(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func TestSwarm_ToolDefinitionErrorHaltsBeforeLLM(t *testing.T) {
	t.Parallel()
	reg, err := tool.NewRegistry(unmarshalableSchemaTool{})
	if err != nil {
		t.Fatal(err)
	}
	p := &recordingProvider{plan: []schema.Message{schema.AssistantMessage("unreachable")}}
	a := swarmAgent("a", p)
	a.Tools = reg
	_, err = RunSwarm(context.Background(), SwarmConfig{Agents: []*SwarmAgent{a}, Start: "a"}, "hi")
	if err == nil || !strings.Contains(err.Error(), `council: agent "a" tool defs`) {
		t.Fatalf("err = %v, want a tool-defs error", err)
	}
	if !strings.Contains(err.Error(), "broken_schema") {
		t.Errorf("err = %q, want it to name the tool", err)
	}
	if len(p.requests) != 0 {
		t.Errorf("LLM called %d times despite the tool-defs failure", len(p.requests))
	}
}

func TestSwarm_ToolCallWithoutRegistryErrors(t *testing.T) {
	t.Parallel()
	p := &recordingProvider{plan: []schema.Message{
		toolCallMsg(schema.ToolCall{ID: "c1", Name: "search", Arguments: json.RawMessage(`{}`)}),
	}}
	_, err := RunSwarm(context.Background(), SwarmConfig{Agents: []*SwarmAgent{swarmAgent("a", p)}, Start: "a"}, "hi")
	if err == nil || !strings.Contains(err.Error(), `agent "a" produced tool calls but has nil Tools`) {
		t.Fatalf("err = %v, want the nil-Tools error", err)
	}
}

// TestSwarm_ExhaustedMaxIterations verifies an agent that never stops
// calling tools is capped at MaxIterations: the run fails, and the
// activation's own result still carries the transcript it built.
func TestSwarm_ExhaustedMaxIterations(t *testing.T) {
	t.Parallel()
	type pingIn struct{}
	type pingOut struct{ Pong bool }
	ping, err := tool.NewTool("ping", "replies pong",
		func(context.Context, pingIn) (pingOut, error) { return pingOut{Pong: true}, nil })
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewRegistry(ping)
	if err != nil {
		t.Fatal(err)
	}
	call := func(id string) schema.Message {
		return toolCallMsg(schema.ToolCall{ID: id, Name: "ping", Arguments: json.RawMessage(`{}`)})
	}
	newAgent := func() (*SwarmAgent, *recordingProvider) {
		p := &recordingProvider{plan: []schema.Message{call("c1"), call("c2"), schema.AssistantMessage("too late")}}
		a := swarmAgent("a", p)
		a.Tools = reg
		a.MaxIterations = 2
		return a, p
	}
	const wantErr = `agent "a" exhausted MaxIterations (2)`

	t.Run("run fails", func(t *testing.T) {
		t.Parallel()
		a, p := newAgent()
		out, err := RunSwarm(context.Background(), SwarmConfig{Agents: []*SwarmAgent{a}, Start: "a"}, "hi")
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("err = %v, want the MaxIterations error", err)
		}
		if out != "" {
			t.Errorf("final = %q, want empty", out)
		}
		if len(p.requests) != 2 {
			t.Errorf("LLM calls = %d, want 2 (capped)", len(p.requests))
		}
	})

	t.Run("activation transcript", func(t *testing.T) {
		t.Parallel()
		a, _ := newAgent()
		node := makeSwarmAgentNode(a, map[string]*SwarmAgent{"a": a}, nil)
		s, err := node(context.Background(), SwarmState{Messages: []schema.Message{schema.UserMessage("hi")}, Active: "a"})
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("err = %v, want the MaxIterations error", err)
		}
		if s.Final != "" || s.Hops != 1 {
			t.Errorf("state Final = %q Hops = %d, want empty and 1", s.Final, s.Hops)
		}
		// user + (assistant tool call + tool result) x 2.
		if len(s.Messages) != 5 {
			t.Fatalf("Messages = %d, want 5", len(s.Messages))
		}
		for _, id := range []string{"c1", "c2"} {
			if !strings.Contains(toolResultFor(s.Messages, id), "Pong") {
				t.Errorf("missing tool result for %s in %+v", id, s.Messages)
			}
		}
	})
}

// TestSwarm_ReplacesPriorSystemMessages verifies the active agent only
// sees its own system prompt, never one left in the shared history.
func TestSwarm_ReplacesPriorSystemMessages(t *testing.T) {
	t.Parallel()
	p := &recordingProvider{plan: []schema.Message{schema.AssistantMessage("done")}}
	r, err := NewSwarm(SwarmConfig{Agents: []*SwarmAgent{swarmAgent("solo", p)}, Start: "solo"})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), SwarmState{
		Messages: []schema.Message{schema.SystemMessage("stale prompt from another agent"), schema.UserMessage("hi")},
		Active:   "solo",
	})
	if err != nil {
		t.Fatal(err)
	}
	if final.Final != "done" {
		t.Errorf("Final = %q, want done", final.Final)
	}
	if len(p.requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(p.requests))
	}
	msgs := p.requests[0].Messages
	var systems []string
	for _, m := range msgs {
		if m.Role == schema.RoleSystem {
			systems = append(systems, m.Text())
		}
	}
	if len(systems) != 1 || !strings.Contains(systems[0], "You are agent solo") {
		t.Errorf("system messages = %q, want only solo's prompt", systems)
	}
	if len(msgs) != 2 || msgs[1].Role != schema.RoleUser {
		t.Errorf("request messages = %+v, want [system user]", msgs)
	}
}

// TestSwarm_HandoffAcknowledgesEveryCallInTheTurn verifies that a handoff
// whose arguments carry no usable task still transfers control, and that
// sibling tool calls in the same turn are acknowledged as skipped (never
// executed).
func TestSwarm_HandoffAcknowledgesEveryCallInTheTurn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args json.RawMessage
	}{
		{name: "no arguments", args: nil},
		{name: "malformed arguments", args: json.RawMessage(`not json`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &perAgentProvider{
				plans: map[string][]schema.Message{
					"researcher": {toolCallMsg(
						schema.ToolCall{ID: "s1", Name: "search", Arguments: json.RawMessage(`{}`)},
						schema.ToolCall{ID: "h1", Name: handoffToolName("writer"), Arguments: tc.args},
					)},
					"writer": {schema.AssistantMessage("written")},
				},
				calls: map[string]int{},
			}
			researcher := swarmAgent("researcher", p)
			researcher.Handoffs = []string{"writer"}
			r, err := NewSwarm(SwarmConfig{Agents: []*SwarmAgent{researcher, swarmAgent("writer", p)}, Start: "researcher"})
			if err != nil {
				t.Fatal(err)
			}
			final, err := r.Invoke(context.Background(), SwarmState{Messages: []schema.Message{schema.UserMessage("go")}, Active: "researcher"})
			if err != nil {
				t.Fatal(err)
			}
			if final.Final != "written" || p.calls["writer"] != 1 {
				t.Errorf("Final = %q, writer calls = %d; want control transferred to writer", final.Final, p.calls["writer"])
			}
			if got := toolResultFor(final.Messages, "h1"); got != "Control handed off to writer." {
				t.Errorf("handoff result = %q, want the bare acknowledgment (no task)", got)
			}
			want := `Tool "search" skipped because control was handed off to writer in the same turn.`
			if got := toolResultFor(final.Messages, "s1"); got != want {
				t.Errorf("sibling result = %q, want %q", got, want)
			}
		})
	}
}
