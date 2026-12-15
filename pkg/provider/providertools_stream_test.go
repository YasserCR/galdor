package provider

import (
	"context"
	"testing"

	"github.com/YasserCR/galdor/pkg/schema"
)

// TestCollectStream_KeepsStructuredContent checks that a stream whose
// terminal message holds provider tool parts and cited text keeps that
// content as the adapter assembled it, instead of one rebuilt text part.
func TestCollectStream_KeepsStructuredContent(t *testing.T) {
	t.Parallel()
	cited := schema.TextPart("Go 1.27 is out.")
	cited.Grounding = &schema.Grounding{Citations: []schema.Citation{{URL: "https://go.dev/doc/go1.27"}}}
	content := []schema.ContentPart{
		schema.ThinkingPart("look it up"),
		schema.ProviderToolCallPart(schema.ProviderToolContent{ID: "s1", Kind: schema.ProviderToolWebSearch}),
		schema.ProviderToolResultPart(schema.ProviderToolContent{ID: "s1", Kind: schema.ProviderToolWebSearch}),
		schema.TextPart("Per the release notes, "),
		cited,
	}
	r := &fakeStream{events: []Event{
		{Type: EventMessageStart, Model: "m"},
		{Type: EventContentDelta, ContentDelta: "Per the release notes, "},
		{Type: EventContentDelta, ContentDelta: "Go 1.27 is out."},
		{Type: EventMessageStop, StopReason: schema.StopReasonEndTurn,
			Message: &schema.Message{Role: schema.RoleAssistant, Content: content}},
	}}
	resp, err := CollectStream(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	got := resp.Message.Content
	if len(got) != len(content) {
		t.Fatalf("content = %+v, want the adapter's %d parts", got, len(content))
	}
	if got[1].ProviderTool == nil || got[1].ProviderTool.ID != "s1" || got[4].Grounding == nil {
		t.Errorf("content lost its provider tool part or citations: %+v", got)
	}
	if resp.Message.Text() != "Per the release notes, Go 1.27 is out." {
		t.Errorf("Text() = %q", resp.Message.Text())
	}
}

// TestCollectStream_PlainTerminalMessageStillRebuilds checks that a
// terminal message without provider tool parts or citations does not
// replace the content rebuilt from the deltas.
func TestCollectStream_PlainTerminalMessageStillRebuilds(t *testing.T) {
	t.Parallel()
	r := &fakeStream{events: []Event{
		{Type: EventContentDelta, ContentDelta: "hello"},
		{Type: EventMessageStop, StopReason: schema.StopReasonEndTurn,
			Message: &schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{schema.TextPart("ignored")}}},
	}}
	resp, err := CollectStream(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Message.Content) != 1 || resp.Message.Content[0].Text != "hello" {
		t.Errorf("content = %+v, want the one text part from the deltas", resp.Message.Content)
	}
}
