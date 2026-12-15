package replay

import (
	"encoding/json"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func fingerprintedCall() RecordedCall {
	return RecordedCall{
		Model:      "m",
		Prompt:     []schema.Message{schema.SystemMessage("Be brief."), schema.UserMessage("latest Go?")},
		Tools:      []schema.ToolDef{{Name: "add", Description: "Add", Schema: json.RawMessage(`{"type":"object"}`)}},
		ToolChoice: provider.ToolChoiceAuto,
	}
}

// TestFingerprint_UnchangedWithoutProviderTools pins the fingerprint of
// a call without provider tools to the value v1.10.0 computed for it, so
// fixtures recorded before provider tools existed keep matching.
func TestFingerprint_UnchangedWithoutProviderTools(t *testing.T) {
	t.Parallel()
	const v1100 = "c37af3f5365f58aa58aff626955280768c005e32e92e3df994d9c8600d36c269"
	got, err := fingerprintedCall().Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if got != v1100 {
		t.Errorf("fingerprint = %s, want %s", got, v1100)
	}
}

// TestFingerprint_FoldsProviderTools checks that the provider tools a
// request declares take part in matching, on both the recorded and the
// incoming side.
func TestFingerprint_FoldsProviderTools(t *testing.T) {
	t.Parallel()
	plain := fingerprintedCall()
	withSearch := fingerprintedCall()
	withSearch.ProviderTools = []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}
	a, err := plain.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	b, err := withSearch.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("provider tools do not change the fingerprint")
	}
	req, err := fingerprintRequest(provider.Request{
		Model: withSearch.Model, Messages: withSearch.Prompt, Tools: withSearch.Tools,
		ToolChoice: withSearch.ToolChoice, ProviderTools: withSearch.ProviderTools,
	})
	if err != nil {
		t.Fatal(err)
	}
	if req != b {
		t.Error("an incoming request does not fingerprint like the recording it repeats")
	}
}
