package replay_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/replay"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestMode_String(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode replay.Mode
		want string
	}{
		{replay.ModeStrict, "strict"},
		{replay.ModeLenient, "lenient"},
		{replay.Mode(7), "Mode(7)"},
	} {
		if got := tc.mode.String(); got != tc.want {
			t.Errorf("Mode(%d).String() = %q, want %q", int(tc.mode), got, tc.want)
		}
	}
}

func TestProvider_Surface(t *testing.T) {
	t.Parallel()
	p := replay.NewProvider(nil, replay.ModeStrict)
	if got := p.Name(); got != "replay" {
		t.Errorf("Name = %q", got)
	}
	caps := p.Capabilities()
	if !caps.ToolCalling || caps.Streaming {
		t.Errorf("Capabilities = %+v, want tool calling without streaming", caps)
	}
	r, err := p.Stream(context.Background(), provider.Request{})
	if !errors.Is(err, provider.ErrUnsupported) || r != nil {
		t.Errorf("Stream = %v, %v; want nil, ErrUnsupported", r, err)
	}
}

func TestProvider_RemainingCountsDown(t *testing.T) {
	t.Parallel()
	a := []schema.Message{schema.UserMessage("a")}
	b := []schema.Message{schema.UserMessage("b")}
	p := replay.NewProvider([]replay.RecordedCall{recordedCall(a, "1"), recordedCall(b, "2")}, replay.ModeStrict)
	if got := p.Remaining(); got != 2 {
		t.Fatalf("Remaining before replay = %d, want 2", got)
	}
	if _, err := p.Generate(context.Background(), provider.Request{Messages: a}); err != nil {
		t.Fatal(err)
	}
	if got := p.Remaining(); got != 1 {
		t.Errorf("Remaining after one call = %d, want 1", got)
	}
}

// unencodable is a prompt whose matching surface cannot be JSON-encoded:
// its tool call carries arguments that are not JSON.
func unencodable() []schema.Message {
	return []schema.Message{
		schema.UserMessage("hi"),
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "c1", Name: "t", Arguments: json.RawMessage(`{broken`)}}},
	}
}

// TestProvider_UnencodableSurfaceNeverMatches checks that a prompt that
// cannot be fingerprinted fails with an error of its own instead of
// matching, or being reported as a plain mismatch, in either mode.
func TestProvider_UnencodableSurfaceNeverMatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	good := []schema.Message{schema.UserMessage("hi")}

	t.Run("strict recorded", func(t *testing.T) {
		t.Parallel()
		p := replay.NewProvider([]replay.RecordedCall{recordedCall(unencodable(), "x")}, replay.ModeStrict)
		_, err := p.Generate(ctx, provider.Request{Messages: good})
		if err == nil || !strings.Contains(err.Error(), "fingerprint recorded call 1") {
			t.Errorf("err = %v, want a recorded-call fingerprint error", err)
		}
		if errors.Is(err, replay.ErrPromptMismatch) {
			t.Errorf("err = %v reported as a prompt mismatch", err)
		}
	})
	t.Run("strict incoming", func(t *testing.T) {
		t.Parallel()
		p := replay.NewProvider([]replay.RecordedCall{recordedCall(good, "x")}, replay.ModeStrict)
		_, err := p.Generate(ctx, provider.Request{Messages: unencodable()})
		if err == nil || !strings.Contains(err.Error(), "fingerprint incoming request") {
			t.Errorf("err = %v, want an incoming-request fingerprint error", err)
		}
	})
	t.Run("lenient", func(t *testing.T) {
		t.Parallel()
		// The unencodable recording is skipped; the other one still plays.
		p := replay.NewProvider([]replay.RecordedCall{
			recordedCall(unencodable(), "never"),
			recordedCall(good, "served"),
		}, replay.ModeLenient)
		resp, err := p.Generate(ctx, provider.Request{Messages: good})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Message.Text() != "served" {
			t.Errorf("reply = %q, want served", resp.Message.Text())
		}
		_, err = p.Generate(ctx, provider.Request{Messages: unencodable()})
		if err == nil || !strings.Contains(err.Error(), "fingerprint incoming request") {
			t.Errorf("err = %v, want an incoming-request fingerprint error", err)
		}
		if errors.Is(err, replay.ErrUnknownPrompt) {
			t.Errorf("err = %v reported as an unknown prompt", err)
		}
	})
}

// TestProvider_MismatchNamesShortFingerprints checks that a strict-mode
// mismatch reports the call number and abbreviated fingerprints.
func TestProvider_MismatchNamesShortFingerprints(t *testing.T) {
	t.Parallel()
	rec := recordedCall([]schema.Message{schema.UserMessage("hi")}, "x")
	want, err := rec.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	p := replay.NewProvider([]replay.RecordedCall{rec}, replay.ModeStrict)
	_, err = p.Generate(context.Background(), provider.Request{Messages: []schema.Message{schema.UserMessage("bye")}})
	if !errors.Is(err, replay.ErrPromptMismatch) {
		t.Fatalf("err = %v, want ErrPromptMismatch", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "call 1 expected fingerprint "+want[:12]+",") || strings.Contains(msg, want) {
		t.Errorf("err = %q, want call 1 and the 12-character fingerprint %s", msg, want[:12])
	}
}

// TestProvider_ImageDataAndRawAreDeepCopied checks that mutating the image
// bytes or the raw provider payload of a replayed response does not reach
// the recording.
func TestProvider_ImageDataAndRawAreDeepCopied(t *testing.T) {
	t.Parallel()
	prompt := []schema.Message{schema.UserMessage("draw")}
	call := replay.RecordedCall{
		Prompt: prompt,
		Response: &provider.Response{
			Message: schema.Message{
				Role: schema.RoleAssistant,
				Content: []schema.ContentPart{{Type: schema.ContentTypeImage,
					Image: &schema.ImageContent{Data: []byte{1, 2, 3}, Media: "image/png"}}},
			},
			ProviderRaw: []byte(`{"id":"r1"}`),
		},
	}
	p := replay.NewProvider([]replay.RecordedCall{call}, replay.ModeStrict)
	resp, err := p.Generate(context.Background(), provider.Request{Messages: prompt})
	if err != nil {
		t.Fatal(err)
	}
	resp.Message.Content[0].Image.Data[0] = 9
	resp.ProviderRaw[2] = 'X'

	p.Reset()
	again, err := p.Generate(context.Background(), provider.Request{Messages: prompt})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Message.Content[0].Image.Data, []byte{1, 2, 3}) {
		t.Errorf("image data was aliased: %v", again.Message.Content[0].Image.Data)
	}
	if string(again.ProviderRaw) != `{"id":"r1"}` {
		t.Errorf("provider raw was aliased: %s", again.ProviderRaw)
	}
}

func TestSaveToFile_StampsCurrentVersion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fixture.json")
	if err := replay.SaveToFile(replay.Recording{Calls: []replay.RecordedCall{
		recordedCall([]schema.Message{schema.UserMessage("hi")}, "hello"),
	}}, path); err != nil {
		t.Fatal(err)
	}
	rec, err := replay.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Version != replay.CurrentFixtureVersion {
		t.Errorf("version = %d, want %d", rec.Version, replay.CurrentFixtureVersion)
	}
}

func TestSaveToFile_UnencodableRecording(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fixture.json")
	err := replay.SaveToFile(replay.Recording{Calls: []replay.RecordedCall{recordedCall(unencodable(), "x")}}, path)
	if err == nil || !strings.Contains(err.Error(), "replay: marshal") {
		t.Fatalf("err = %v, want a marshal error", err)
	}
	if _, statErr := replay.LoadFromFile(path); statErr == nil {
		t.Error("a fixture file was written for a recording that failed to encode")
	}
}

func TestLoadFromFile_ReadAndDecodeErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	garbage := filepath.Join(dir, "garbage.json")
	if err := os.WriteFile(garbage, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path, want string }{
		{"missing file", filepath.Join(dir, "absent.json"), "replay: read "},
		{"malformed JSON", garbage, "replay: decode "},
	} {
		_, err := replay.LoadFromFile(tc.path)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.path) {
			t.Errorf("%s: err = %v, want %q naming %s", tc.name, err, tc.want, tc.path)
		}
	}
}
