package observability

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/YasserCR/galdor/pkg/schema"
)

// TestMessagesRoundTrip checks that every message shape galdor sends
// survives gen_ai.input.messages unchanged, which replay depends on.
func TestMessagesRoundTrip(t *testing.T) {
	t.Parallel()
	msgs := []schema.Message{
		{Role: schema.RoleSystem, Content: []schema.ContentPart{schema.TextPart("Be brief.")},
			CacheControl: &schema.CacheControl{Type: "ephemeral"}},
		{Role: schema.RoleUser, Name: "ana", Content: []schema.ContentPart{
			schema.TextPart("What is in these?"),
			{Type: schema.ContentTypeImage, Image: &schema.ImageContent{URL: "https://example.com/a.png", Media: "image/png"}},
			{Type: schema.ContentTypeImage, Image: &schema.ImageContent{Data: []byte{0x89, 'P', 'N', 'G'}, Media: "image/png"}},
		}},
		{Role: schema.RoleAssistant,
			Content: []schema.ContentPart{
				{Type: schema.ContentTypeThinking, Text: "thinking", Signature: "sig-1"},
				{Type: schema.ContentTypeRedactedThinking, Signature: "b3BhcXVl"},
				schema.TextPart("Checking."),
			},
			ToolCalls: []schema.ToolCall{
				{ID: "c1", Name: "weather", Arguments: json.RawMessage(`{"city":"Lima"}`), Signature: "ts"},
				{ID: "c2", Name: "broken", Arguments: json.RawMessage(`{"city":`)},
				{ID: "c3", Name: "noargs"},
			}},
		schema.ToolResultMessage("c1", "18°C"),
		{Role: schema.RoleTool, ToolCallID: "c2", Content: []schema.ContentPart{
			schema.TextPart("part one"), schema.TextPart("part two"),
		}},
		{Role: schema.RoleTool, ToolCallID: "c3"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "c4", Name: "x", Arguments: json.RawMessage(`{}`)}}},
		{Role: schema.RoleUser, Content: []schema.ContentPart{{Type: "audio", Text: "future part type"}}},
	}
	got, err := DecodeInputMessages(encodeInputMessages(msgs, true))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, msgs) {
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(msgs)
		t.Errorf("round trip changed the messages\n got: %s\nwant: %s", gj, wj)
	}
}

func TestToolDefinitionsRoundTrip(t *testing.T) {
	t.Parallel()
	defs := []schema.ToolDef{
		{Name: "weather", Description: "Look up the weather", Schema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`)},
		{Name: "bare"},
	}
	got, err := DecodeToolDefinitions(encodeToolDefinitions(defs))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, defs) {
		t.Errorf("got %+v, want %+v", got, defs)
	}
}

// TestDecodeForeignMessages reads messages another instrumentation
// wrote: a tool response that is a JSON object, and part types galdor
// doesn't model.
func TestDecodeForeignMessages(t *testing.T) {
	t.Parallel()
	raw := `[{"role":"tool","parts":[{"type":"tool_call_response","id":"c1","response":{"temp":18}}]},` +
		`{"role":"user","parts":[{"type":"file","file_id":"f1"},{"type":"text","content":"hi"}]}]`
	got, err := DecodeInputMessages(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ToolCallID != "c1" || got[0].Text() != `{"temp":18}` {
		t.Errorf("tool message = %+v", got[0])
	}
	if got[1].Text() != "hi" {
		t.Errorf("user message = %+v", got[1])
	}
	if _, err := DecodeInputMessages("not json"); err == nil {
		t.Error("want an error for malformed input")
	}
}
