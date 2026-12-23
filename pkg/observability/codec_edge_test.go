package observability

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/schema"
)

// TestEncodeInputMessages_DropsImageWithoutPayload checks that an image
// part with no image attached is left out instead of being recorded as
// an empty part.
func TestEncodeInputMessages_DropsImageWithoutPayload(t *testing.T) {
	t.Parallel()
	got := encodeInputMessages([]schema.Message{{
		Role:    schema.RoleUser,
		Content: []schema.ContentPart{{Type: schema.ContentTypeImage}, schema.TextPart("caption")},
	}}, false)
	want := `[{"role":"user","parts":[{"type":"text","content":"caption"}]}]`
	if got != want {
		t.Errorf("input.messages = %s, want %s", got, want)
	}
}

// TestEncodeInputMessages_UnencodableIsOmitted checks that a request whose
// messages cannot be encoded yields no attribute value rather than
// malformed JSON.
func TestEncodeInputMessages_UnencodableIsOmitted(t *testing.T) {
	t.Parallel()
	got := encodeInputMessages([]schema.Message{{
		Role: schema.RoleAssistant,
		Content: []schema.ContentPart{{
			Type:         schema.ContentTypeProviderToolCall,
			ProviderTool: &schema.ProviderToolContent{ID: "p1", Input: json.RawMessage(`{not json`)},
		}},
	}}, false)
	if got != "" {
		t.Errorf("input.messages = %q, want empty", got)
	}
	if got := encodeInputMessages(nil, false); got != "" {
		t.Errorf("no messages encoded as %q, want empty", got)
	}
}

func TestEncodeOutputMessage_DefaultsAndEmpty(t *testing.T) {
	t.Parallel()
	// A response without a role is recorded as the assistant's.
	got := encodeOutputMessage(schema.Message{Content: []schema.ContentPart{schema.TextPart("hi")}}, false)
	if want := `[{"role":"assistant","parts":[{"type":"text","content":"hi"}]}]`; got != want {
		t.Errorf("output.messages = %s, want %s", got, want)
	}
	// A response with nothing to record yields no attribute.
	if got := encodeOutputMessage(schema.Message{}, false); got != "" {
		t.Errorf("empty message encoded as %q, want empty", got)
	}
	// Reasoning alone, without reasoning capture, is nothing to record.
	if got := encodeOutputMessage(schema.Message{Content: []schema.ContentPart{schema.ThinkingPart("hmm")}}, false); got != "" {
		t.Errorf("reasoning-only message encoded as %q without reasoning capture", got)
	}
}

// TestToolDefinitions_InvalidSchemaKeptVerbatim checks that a tool schema
// that is not valid JSON is recorded as a string and read back unchanged.
func TestToolDefinitions_InvalidSchemaKeptVerbatim(t *testing.T) {
	t.Parallel()
	defs := []schema.ToolDef{{Name: "broken", Description: "d", Schema: json.RawMessage(`{"type":`)}}
	raw := encodeToolDefinitions(defs)
	if want := `[{"type":"function","name":"broken","description":"d","parameters_raw":"{\"type\":"}]`; raw != want {
		t.Errorf("tool.definitions = %s, want %s", raw, want)
	}
	got, err := DecodeToolDefinitions(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, defs) {
		t.Errorf("got %+v, want %+v", got, defs)
	}
}

func TestDecodeToolDefinitions_Malformed(t *testing.T) {
	t.Parallel()
	_, err := DecodeToolDefinitions(`{"type":"function"}`)
	if err == nil || !strings.Contains(err.Error(), "decode tool definitions") {
		t.Errorf("err = %v, want a decode tool definitions error", err)
	}
}

// TestDecodeMessages_ToolMessageWithExtraParts checks that parts recorded
// next to a tool response are kept after the response's content.
func TestDecodeMessages_ToolMessageWithExtraParts(t *testing.T) {
	t.Parallel()
	raw := `[{"role":"tool","parts":[` +
		`{"type":"tool_call_response","id":"c1","response":"18 C"},` +
		`{"type":"text","content":"source: station 4"}]}]`
	got, err := DecodeInputMessages(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []schema.Message{{
		Role:       schema.RoleTool,
		ToolCallID: "c1",
		Content:    []schema.ContentPart{schema.TextPart("18 C"), schema.TextPart("source: station 4")},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestDecodeMessages_EmptyToolResponse(t *testing.T) {
	t.Parallel()
	got, err := DecodeInputMessages(`[{"role":"tool","parts":[{"type":"tool_call_response","id":"c9"}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ToolCallID != "c9" || len(got[0].Content) != 0 {
		t.Errorf("got %+v, want a tool message for c9 with no content", got)
	}
}

// TestDecodeMessages_BadBlob checks that an image blob that is not
// base64 fails decoding, both as a message part and nested inside a
// tool response.
func TestDecodeMessages_BadBlob(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"message part": `[{"role":"user","parts":[{"type":"blob","modality":"image","content":"%%%"}]}]`,
		"tool response": `[{"role":"tool","parts":[{"type":"tool_call_response","id":"c1",` +
			`"response":[{"type":"blob","modality":"image","content":"%%%"}]}]}]`,
	} {
		_, err := DecodeInputMessages(raw)
		if err == nil {
			t.Errorf("%s: want an error for a malformed blob", name)
			continue
		}
		if !strings.Contains(err.Error(), "decode messages") || !strings.Contains(err.Error(), "blob part") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// TestDecodeOutputMessages_ToolResponseWithParts round-trips a tool
// message whose result is more than a single text part.
func TestDecodeOutputMessages_ToolResponseWithParts(t *testing.T) {
	t.Parallel()
	msg := schema.Message{
		Role:       schema.RoleTool,
		ToolCallID: "c2",
		Content: []schema.ContentPart{
			schema.TextPart("chart:"),
			{Type: schema.ContentTypeImage, Image: &schema.ImageContent{Data: []byte{1, 2, 3}, Media: "image/png"}},
		},
	}
	raw := encodeInputMessages([]schema.Message{msg}, false)
	got, err := DecodeOutputMessages(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], msg) {
		t.Errorf("got %+v, want %+v", got, msg)
	}
}
