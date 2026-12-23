package replay

import (
	"testing"

	"github.com/YasserCR/galdor/internal/store"
	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/schema"
)

// TestCallFromSpan_UsageNumberTypes checks that token counts are read
// whatever numeric type the span carries them as: float64 after a JSON
// round trip through the store, int64 straight from an OpenTelemetry
// span, or int. Values of any other type count as zero.
func TestCallFromSpan_UsageNumberTypes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value any
		want  int
	}{
		{"float64", float64(42), 42},
		{"int64", int64(42), 42},
		{"int", 42, 42},
		{"string", "42", 0},
		{"bool", true, 0},
	} {
		sp := store.Span{
			SpanID: "s1",
			Attributes: map[string]any{
				observability.AttrGenAIInputMessages:     `[{"role":"user","parts":[{"type":"text","content":"hi"}]}]`,
				observability.AttrGenAIOutputMessages:    `[{"role":"assistant","parts":[{"type":"text","content":"hello"}]}]`,
				observability.AttrGenAIUsageInputTokens:  tc.value,
				observability.AttrGenAIUsageOutputTokens: tc.value,
			},
		}
		call, err := callFromSpan(sp)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := schema.Usage{InputTokens: tc.want, OutputTokens: tc.want}
		if call.Response.Usage != want {
			t.Errorf("%s: usage = %+v, want %+v", tc.name, call.Response.Usage, want)
		}
		if call.Response.Message.Text() != "hello" {
			t.Errorf("%s: reply = %q", tc.name, call.Response.Message.Text())
		}
	}
}

func TestShort(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                 "",
		"abc":              "abc",
		"0123456789ab":     "0123456789ab",
		"0123456789abcdef": "0123456789ab",
	} {
		if got := short(in); got != want {
			t.Errorf("short(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCloneResponse_Nil(t *testing.T) {
	t.Parallel()
	if got := cloneResponse(nil); got != nil {
		t.Errorf("cloneResponse(nil) = %+v, want nil", got)
	}
}
