package observability

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// TestInstrumentProvider_ProviderToolsRoundTrip checks that a captured
// span keeps the request's provider tools, the reply's provider tool
// parts and citations, and the web search count, and that the
// recorded messages decode back unchanged.
func TestInstrumentProvider_ProviderToolsRoundTrip(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	cited := schema.TextPart("Go 1.27 is out.")
	cited.Grounding = &schema.Grounding{Citations: []schema.Citation{{URL: "https://go.dev/doc/go1.27", Title: "Go 1.27"}}}
	reply := schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "s1", Kind: schema.ProviderToolWebSearch, Name: "web_search",
			Input: json.RawMessage(`{"query":"go release"}`), Provider: "anthropic", Raw: json.RawMessage(`{"type":"server_tool_use"}`)}),
		schema.ProviderToolResultPart(schema.ProviderToolContent{ID: "s1", Kind: schema.ProviderToolWebSearch,
			Sources: []schema.Source{{URL: "https://go.dev/doc/go1.27", Title: "Go 1.27"}}}),
		cited,
	}}
	p := InstrumentProvider(fakeProvider{resp: &provider.Response{
		Message: reply, StopReason: schema.StopReasonEndTurn,
		Usage: schema.Usage{InputTokens: 10, OutputTokens: 5, WebSearches: 2},
	}}, tp.Tracer("test"), WithCaptureContent(true))
	tools := []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch, Native: json.RawMessage(`{"type":"web_search_20250305","name":"web_search","max_uses":3}`)}}
	if _, err := p.Generate(context.Background(), provider.Request{
		Model: "m", Messages: []schema.Message{schema.UserMessage("latest Go?")}, ProviderTools: tools,
	}); err != nil {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	if got := a[AttrGaldorUsageWebSearches].AsInt64(); got != 2 {
		t.Errorf("%s = %d, want 2", AttrGaldorUsageWebSearches, got)
	}
	var gotTools []schema.ProviderTool
	if err := json.Unmarshal([]byte(a[AttrGaldorProviderTools].AsString()), &gotTools); err != nil {
		t.Fatalf("%s: %v", AttrGaldorProviderTools, err)
	}
	if len(gotTools) != 1 || gotTools[0].Kind != schema.ProviderToolWebSearch || string(gotTools[0].Native) != string(tools[0].Native) {
		t.Errorf("provider tools = %+v", gotTools)
	}
	out, err := DecodeOutputMessages(a[AttrGenAIOutputMessages].AsString())
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !reflect.DeepEqual(out[0], reply) {
		t.Errorf("decoded reply = %+v\nwant %+v", out, reply)
	}
}

// TestInstrumentProvider_NoProviderToolsNoAttribute checks that a request
// without provider tools records no provider tools attribute.
func TestInstrumentProvider_NoProviderToolsNoAttribute(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	p := InstrumentProvider(fakeProvider{resp: &provider.Response{Message: schema.AssistantMessage("hi")}},
		tp.Tracer("test"), WithCaptureContent(true))
	if _, err := p.Generate(context.Background(), provider.Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	for _, k := range []string{AttrGaldorProviderTools, AttrGaldorUsageWebSearches} {
		if _, ok := a[k]; ok {
			t.Errorf("%s recorded for a request without provider tools", k)
		}
	}
}

// TestInstrumentProvider_StreamRecordsWhatTheCallerGets checks that a
// streamed reply whose terminal message holds provider tool parts and
// cited text, with the function calls left to the deltas, is recorded
// as provider.CollectStream hands it to the caller: content and calls.
func TestInstrumentProvider_StreamRecordsWhatTheCallerGets(t *testing.T) {
	t.Parallel()
	exp, tp := newRecorder(t)
	cited := schema.TextPart("Go 1.27 is out.")
	cited.Grounding = &schema.Grounding{Citations: []schema.Citation{{URL: "https://go.dev/doc/go1.27", Title: "Go 1.27", Start: 0, End: 6}}}
	terminal := schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "s1", Kind: schema.ProviderToolWebSearch, Name: "web_search",
			Input: json.RawMessage(`{"query":"go release"}`), Provider: "google"}),
		schema.ProviderToolResultPart(schema.ProviderToolContent{ID: "s1", Kind: schema.ProviderToolWebSearch,
			Sources: []schema.Source{{URL: "https://go.dev/doc/go1.27", Title: "Go 1.27"}}, Provider: "google"}),
		cited,
	}}
	p := InstrumentProvider(fakeProvider{stream: &scriptedStream{events: []provider.Event{
		{Type: provider.EventMessageStart, Model: "m-1"},
		{Type: provider.EventContentDelta, ContentDelta: "Go 1.27 is out."},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", Name: "days_between", ArgumentsDelta: `{"from":`}},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", ArgumentsDelta: `"2026-08-01"}`}},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonToolUse, Message: &terminal},
	}}}, tp.Tracer("test"), WithCaptureContent(true))
	r, err := p.Stream(context.Background(), provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := provider.CollectStream(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Message.ToolCalls) != 1 {
		t.Fatalf("caller got %d tool calls, want 1", len(got.Message.ToolCalls))
	}
	a := attrMap(exp.GetSpans()[0].Attributes)
	out, err := DecodeOutputMessages(a[AttrGenAIOutputMessages].AsString())
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !reflect.DeepEqual(out[0], got.Message) {
		t.Errorf("recorded reply = %+v\ncaller got     %+v", out, got.Message)
	}
}
