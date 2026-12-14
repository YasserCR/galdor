package replay

import "testing"

func TestRecordedStopReason(t *testing.T) {
	t.Parallel()
	// Current recordings: galdor's value next to the semconv string slice.
	if got := recordedStopReason(map[string]any{
		"galdor.response.stop_reason":    "tool_use",
		"gen_ai.response.finish_reasons": []any{"tool_call"},
	}); got != "tool_use" {
		t.Errorf("current recording = %q, want tool_use", got)
	}
	// Older recordings carried galdor's value as the finish_reasons string.
	if got := recordedStopReason(map[string]any{"gen_ai.response.finish_reasons": "end_turn"}); got != "end_turn" {
		t.Errorf("older recording = %q, want end_turn", got)
	}
}
