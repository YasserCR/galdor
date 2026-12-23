package provider_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// failingStreamProv fails every Stream call with err.
type failingStreamProv struct {
	stubProv
	err error
}

func (p *failingStreamProv) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, p.err
}

func TestThinkingWrappers_PassThroughNameAndCapabilities(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(provider.Provider) provider.Provider{
		"strip":   provider.StripThinkingBlocks,
		"extract": provider.ExtractThinkingBlocks,
	} {
		p := wrap(&stubProv{})
		if got := p.Name(); got != "stub" {
			t.Errorf("%s: Name = %q, want stub", name, got)
		}
		if got := p.Capabilities(); got != (provider.Capabilities{}) {
			t.Errorf("%s: Capabilities = %+v, want the inner value", name, got)
		}
	}
}

func TestExtractThinkingBlocks_NilInnerPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil inner")
		}
	}()
	_ = provider.ExtractThinkingBlocks(nil)
}

func TestThinkingWrappers_StreamErrorReturned(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("dial failed")
	for _, wrap := range []func(provider.Provider) provider.Provider{
		provider.StripThinkingBlocks, provider.ExtractThinkingBlocks,
	} {
		sr, err := wrap(&failingStreamProv{err: sentinel}).Stream(context.Background(), provider.Request{})
		if !errors.Is(err, sentinel) {
			t.Errorf("err = %v, want the inner error", err)
		}
		if sr != nil {
			t.Errorf("reader = %v, want nil", sr)
		}
	}
}

// A '<' that does not open a think block leaves the text byte-for-byte
// unchanged (no trimming) in both modes, and adds no thinking part.
func TestThinkingWrappers_AngleBracketWithoutBlockUnchanged(t *testing.T) {
	t.Parallel()
	const in = "  if a < b then <b>bold</b>  "
	for name, wrap := range map[string]func(provider.Provider) provider.Provider{
		"strip":   provider.StripThinkingBlocks,
		"extract": provider.ExtractThinkingBlocks,
	} {
		p := wrap(&stubProv{resp: &provider.Response{Message: schema.AssistantMessage(in)}})
		resp, err := p.Generate(context.Background(), provider.Request{})
		if err != nil {
			t.Fatalf("%s: err = %v", name, err)
		}
		if got := resp.Message.Text(); got != in {
			t.Errorf("%s: Text = %q, want %q", name, got, in)
		}
		if th := thinkingParts(resp.Message); len(th) != 0 {
			t.Errorf("%s: thinking parts = %v, want none", name, th)
		}
	}
}

func TestExtractThinkingBlocks_SkipsNonTextParts(t *testing.T) {
	t.Parallel()
	inner := &stubProv{resp: &provider.Response{Message: schema.Message{
		Role: schema.RoleAssistant,
		Content: []schema.ContentPart{
			schema.ImagePartURL("http://example.com/img.png"),
			schema.TextPart("<think>why</think>because"),
		},
	}}}
	resp, err := provider.ExtractThinkingBlocks(inner).Generate(context.Background(), provider.Request{})
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 3 {
		t.Fatalf("content = %+v, want image, text, thinking", c)
	}
	if c[0].Image == nil || c[0].Image.URL != "http://example.com/img.png" {
		t.Errorf("image part changed: %+v", c[0])
	}
	if c[1].Text != "because" {
		t.Errorf("text = %q, want because", c[1].Text)
	}
	if c[2].Type != schema.ContentTypeThinking || c[2].Text != "why" {
		t.Errorf("thinking part = %+v", c[2])
	}
}

func TestStripThinkingBlocks_StreamForwardsOtherEvents(t *testing.T) {
	t.Parallel()
	inner := &stubProv{streamEv: []provider.Event{
		{Type: provider.EventMessageStart, Model: "m1"},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: "c1", Name: "lookup"}},
		{Type: provider.EventMessageStop, StopReason: schema.StopReasonToolUse},
	}}
	sr, err := provider.StripThinkingBlocks(inner).Stream(context.Background(), provider.Request{})
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()
	var types []provider.EventType
	for {
		ev, err := sr.Recv(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		switch ev.Type {
		case provider.EventMessageStart:
			if ev.Model != "m1" {
				t.Errorf("start model = %q", ev.Model)
			}
		case provider.EventToolCallDelta:
			if ev.ToolCallDelta == nil || ev.ToolCallDelta.Name != "lookup" {
				t.Errorf("tool delta = %+v", ev.ToolCallDelta)
			}
		}
	}
	want := []provider.EventType{provider.EventMessageStart, provider.EventToolCallDelta, provider.EventMessageStop}
	if len(types) != len(want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Errorf("event[%d] = %s, want %s", i, types[i], want[i])
		}
	}
}

// Text with tags that merely look like think tags must stream through
// unchanged, whatever their length.
func TestStripThinkingBlocks_StreamLookalikeTagsUnchanged(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		deltas []string
	}{
		{"non-tag angle bracket", []string{"a <b", " c"}},
		{"short lookalike tag", []string{"x <thinker> y"}},
		{"long lookalike tag", []string{"x <thinkers-are-welcome-here> y"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var evs []provider.Event
			want := ""
			for _, d := range tc.deltas {
				evs = append(evs, provider.Event{Type: provider.EventContentDelta, ContentDelta: d})
				want += d
			}
			evs = append(evs, provider.Event{Type: provider.EventMessageStop})
			sr, err := provider.StripThinkingBlocks(&stubProv{streamEv: evs}).Stream(context.Background(), provider.Request{})
			if err != nil {
				t.Fatal(err)
			}
			defer sr.Close()
			if got := collectDeltas(t, sr); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}
