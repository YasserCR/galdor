package observability

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestSemconvProviderName_Table(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"google", "gcp.gemini"},
		{"Gemini", "gcp.gemini"},
		{"vertex", "gcp.vertex_ai"},
		{"vertex_ai", "gcp.vertex_ai"},
		{"BEDROCK", "aws.bedrock"},
		{"xai", "x_ai"},
		{"grok", "x_ai"},
		{"moonshot", "moonshot_ai"},
		{"anthropic", "anthropic"},
		// Unknown names pass through with their original case.
		{"MyProvider", "MyProvider"},
		{"", ""},
	} {
		if got := semconvProviderName(tc.in); got != tc.want {
			t.Errorf("semconvProviderName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSemconvFinishReason_Table(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   schema.StopReason
		want string
	}{
		{schema.StopReasonEndTurn, "stop"},
		{schema.StopReasonStopSequence, "stop"},
		{schema.StopReasonMaxTokens, "length"},
		{schema.StopReasonToolUse, "tool_call"},
		{schema.StopReasonRefusal, "content_filter"},
		// Reasons the conventions don't define pass through unchanged.
		{schema.StopReason("pause_turn"), "pause_turn"},
	} {
		if got := semconvFinishReason(tc.in); got != tc.want {
			t.Errorf("semconvFinishReason(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestErrorType_Table(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"canceled", context.Canceled, "canceled"},
		{"wrapped canceled", fmt.Errorf("call: %w", context.Canceled), "canceled"},
		{"deadline", context.DeadlineExceeded, "timeout"},
		{"auth", fmt.Errorf("401: %w", provider.ErrAuth), "auth"},
		{"rate limited", provider.ErrRateLimited, "rate_limited"},
		{"context window", fmt.Errorf("too long: %w", provider.ErrContextWindow), "context_window_exceeded"},
		{"invalid request", provider.ErrInvalidRequest, "invalid_request"},
		{"server", fmt.Errorf("500: %w", provider.ErrServer), "server_error"},
		{"unsupported", provider.ErrUnsupported, "unsupported"},
		{"other", errors.New("boom"), "_OTHER"},
	} {
		if got := errorType(tc.err); got != tc.want {
			t.Errorf("%s: errorType = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOperationOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		span  string
		attrs map[string]any
		want  string
	}{
		{"attribute wins over name", SpanToolExecute, map[string]any{AttrGenAIOperationName: OperationChat}, OperationChat},
		{"current chat span", "chat claude-haiku", map[string]any{AttrGenAIOperationName: OperationChat}, OperationChat},
		{"current agent span", "invoke_agent helper", map[string]any{AttrGenAIOperationName: OperationInvokeAgent}, OperationInvokeAgent},
		{"empty attribute falls back to name", SpanProviderGenerate, map[string]any{AttrGenAIOperationName: ""}, OperationChat},
		{"non-string attribute falls back to name", SpanGraphRun, map[string]any{AttrGenAIOperationName: 7}, OperationInvokeWorkflow},
		{"legacy generate", SpanProviderGenerate, nil, OperationChat},
		{"legacy stream", SpanProviderStream, map[string]any{}, OperationChat},
		{"legacy tool", SpanToolExecute, nil, OperationExecuteTool},
		{"legacy run", SpanGraphRun, nil, OperationInvokeWorkflow},
		{"node hop is no operation", SpanGraphNode, nil, ""},
		{"unknown span", "custom", nil, ""},
	} {
		if got := OperationOf(tc.span, tc.attrs); got != tc.want {
			t.Errorf("%s: OperationOf(%q) = %q, want %q", tc.name, tc.span, got, tc.want)
		}
	}
}
