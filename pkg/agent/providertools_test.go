package agent

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// pausingProvider answers with a scripted sequence of replies and stop
// reasons, recording every request it gets.
type pausingProvider struct {
	replies []schema.Message
	stops   []schema.StopReason
	reqs    []provider.Request
}

func (*pausingProvider) Name() string { return "pausing" }
func (*pausingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true, ProviderTools: true}
}
func (*pausingProvider) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}
func (p *pausingProvider) Generate(_ context.Context, req provider.Request) (*provider.Response, error) {
	i := len(p.reqs)
	p.reqs = append(p.reqs, req)
	if i >= len(p.replies) {
		return nil, errors.New("pausingProvider: script exhausted")
	}
	return &provider.Response{
		Message:    p.replies[i],
		StopReason: p.stops[i],
		Usage:      schema.Usage{InputTokens: 10, OutputTokens: 5, WebSearches: 1},
	}, nil
}

func searchReply(text, id string) schema.Message {
	return schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: id, Kind: schema.ProviderToolWebSearch, Name: "web_search"}),
		schema.ProviderToolResultPart(schema.ProviderToolContent{ID: id, Kind: schema.ProviderToolWebSearch, Name: "web_search"}),
		schema.TextPart(text),
	}}
}

var webSearch = []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}

func TestReAct_ProviderToolsReachEveryRequest(t *testing.T) {
	t.Parallel()
	p := &pausingProvider{
		replies: []schema.Message{searchReply("Go 1.27 is out.", "s1")},
		stops:   []schema.StopReason{schema.StopReasonEndTurn},
	}
	out, err := Run(context.Background(), Config{Provider: p, Model: "m", ProviderTools: webSearch}, "latest Go?")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Go 1.27 is out." {
		t.Errorf("FinalText = %q", out)
	}
	if len(p.reqs) != 1 || len(p.reqs[0].ProviderTools) != 1 || p.reqs[0].ProviderTools[0].Kind != schema.ProviderToolWebSearch {
		t.Fatalf("requests = %+v, want one carrying the web search tool", p.reqs)
	}
	if p.reqs[0].ToolChoice != "" {
		t.Errorf("ToolChoice = %q, want empty: it applies to Tools only", p.reqs[0].ToolChoice)
	}
}

// TestReAct_ContinuesAPausedTurn checks that a reply stopped with
// StopReasonPauseTurn is sent back, with the same provider tools, until
// the turn ends, and that FinalText holds the text of the whole turn.
func TestReAct_ContinuesAPausedTurn(t *testing.T) {
	t.Parallel()
	p := &pausingProvider{
		replies: []schema.Message{searchReply("Searching. ", "s1"), searchReply("Go 1.27 is out.", "s2")},
		stops:   []schema.StopReason{schema.StopReasonPauseTurn, schema.StopReasonEndTurn},
	}
	r, err := NewReAct(Config{Provider: p, Model: "m", ProviderTools: webSearch})
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(context.Background(), State{Messages: []schema.Message{schema.UserMessage("latest Go?")}})
	if err != nil {
		t.Fatal(err)
	}
	if final.FinalText != "Searching. Go 1.27 is out." {
		t.Errorf("FinalText = %q", final.FinalText)
	}
	if final.Iterations != 2 || len(p.reqs) != 2 {
		t.Fatalf("Iterations = %d, calls = %d, want 2 and 2", final.Iterations, len(p.reqs))
	}
	second := p.reqs[1]
	if len(second.Messages) != 2 || second.Messages[1].Content[0].ProviderTool.ID != "s1" {
		t.Fatalf("continuation messages = %+v, want the user turn and the paused reply", second.Messages)
	}
	if len(second.ProviderTools) != 1 {
		t.Errorf("continuation dropped the provider tools")
	}
	if final.Usage.WebSearches != 2 {
		t.Errorf("Usage.WebSearches = %d, want 2", final.Usage.WebSearches)
	}
}

func TestReAct_PausedTurnStopsAtTheIterationCap(t *testing.T) {
	t.Parallel()
	p := &pausingProvider{
		replies: []schema.Message{searchReply("one ", "s1"), searchReply("two ", "s2"), searchReply("three", "s3")},
		stops:   []schema.StopReason{schema.StopReasonPauseTurn, schema.StopReasonPauseTurn, schema.StopReasonPauseTurn},
	}
	out, err := Run(context.Background(), Config{Provider: p, Model: "m", ProviderTools: webSearch, MaxIterations: 2}, "q")
	if !errors.Is(err, ErrMaxIterations) {
		t.Fatalf("err = %v, want ErrMaxIterations", err)
	}
	if out != "one two " || len(p.reqs) != 2 {
		t.Errorf("FinalText = %q after %d calls, want the two paused texts after 2", out, len(p.reqs))
	}
}

func TestReAct_ProviderToolsNeedTheCapability(t *testing.T) {
	t.Parallel()
	req := provider.Request{Model: "m", ProviderTools: webSearch}
	err := provider.Capabilities{ToolCalling: true}.ValidateRequest(req)
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if err := (provider.Capabilities{ProviderTools: true}).ValidateRequest(req); err != nil {
		t.Fatalf("err = %v with the capability", err)
	}
}

// The executor sub-agent of a plan carries the provider tools, resumes a
// paused step, and the planner and replanner run without them.
func TestPlanAndExecute_ExecutorRunsProviderTools(t *testing.T) {
	t.Parallel()
	p := &pausingProvider{
		replies: []schema.Message{
			schema.AssistantMessage(`["find the latest Go release"]`),
			searchReply("Searching. ", "s1"),
			searchReply("Go 1.27.5.", "s2"),
			schema.AssistantMessage(`{"plan": [], "final": "Go 1.27.5 is the latest."}`),
		},
		stops: []schema.StopReason{schema.StopReasonEndTurn, schema.StopReasonPauseTurn, schema.StopReasonEndTurn, schema.StopReasonEndTurn},
	}
	final, err := RunPlanAndExecute(context.Background(), PlanExecuteConfig{Provider: p, Model: "m", ProviderTools: webSearch}, "latest Go?")
	if err != nil || final != "Go 1.27.5 is the latest." {
		t.Fatalf("final %q, err %v", final, err)
	}
	var with []int
	for i, r := range p.reqs {
		if len(r.ProviderTools) > 0 {
			with = append(with, i)
		}
	}
	if !reflect.DeepEqual(with, []int{1, 2}) {
		t.Errorf("requests with provider tools = %v, want the executor's [1 2]", with)
	}
}
