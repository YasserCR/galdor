package schema

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestProviderToolPartsAreNotText(t *testing.T) {
	t.Parallel()
	m := Message{Role: RoleAssistant, Content: []ContentPart{
		ProviderToolCallPart(ProviderToolContent{ID: "s1", Kind: ProviderToolWebSearch, Input: json.RawMessage(`{"query":"go"}`)}),
		ProviderToolResultPart(ProviderToolContent{ID: "s1", Sources: []Source{{URL: "https://go.dev", Title: "Go"}}}),
		TextPart("answer"),
	}}
	if m.Text() != "answer" {
		t.Errorf("Text() = %q, want only the text part", m.Text())
	}
	if !m.Content[0].IsProviderTool() || !m.Content[1].IsProviderTool() || m.Content[2].IsProviderTool() {
		t.Errorf("IsProviderTool = %v %v %v", m.Content[0].IsProviderTool(), m.Content[1].IsProviderTool(), m.Content[2].IsProviderTool())
	}
}

func TestProviderToolContentRoundTripsJSON(t *testing.T) {
	t.Parallel()
	cited := TextPart("Go 1.27 is out.")
	cited.Grounding = &Grounding{
		Citations: []Citation{{URL: "https://go.dev/doc/go1.27", Title: "Go 1.27", CitedText: "Go 1.27", Start: 0, End: 7}},
		Provider:  "anthropic",
		Raw:       json.RawMessage(`[{"type":"web_search_result_location"}]`),
	}
	in := Message{Role: RoleAssistant, Content: []ContentPart{
		ProviderToolCallPart(ProviderToolContent{ID: "s1", Kind: ProviderToolWebSearch, Name: "web_search",
			Input: json.RawMessage(`{"query":"go"}`), Provider: "anthropic", Raw: json.RawMessage(`{"type":"server_tool_use"}`)}),
		cited,
	}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Message
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip changed the message:\n in %+v\nout %+v", in, out)
	}
}

// TestPlainPartsMarshalAsBefore checks that a part without provider
// tool content or citations encodes exactly as it did before those
// fields existed, which keeps replay fingerprints stable.
func TestPlainPartsMarshalAsBefore(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(TextPart("hi"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"type":"text","text":"hi"}` {
		t.Errorf("TextPart marshals as %s", b)
	}
}

func TestUsageAddsWebSearches(t *testing.T) {
	t.Parallel()
	if got := (Usage{WebSearches: 2}).Add(Usage{WebSearches: 3}).WebSearches; got != 5 {
		t.Errorf("WebSearches = %d, want 5", got)
	}
}
