package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

func TestCallIDContext(t *testing.T) {
	t.Parallel()
	if got := tool.CallIDFromContext(context.Background()); got != "" {
		t.Fatalf("empty context: %q", got)
	}
	if got := tool.CallIDFromContext(tool.WithCallID(context.Background(), "c-7")); got != "c-7" {
		t.Fatalf("got %q, want c-7", got)
	}
}

// ExecuteCalls exposes each call's ID to the tool it runs; a call
// without an ID leaves the context without one.
func TestExecuteCalls_PassesCallID(t *testing.T) {
	t.Parallel()
	echo := tool.MustNewTool("echo_id", "Returns the call ID", func(ctx context.Context, _ struct{}) (string, error) {
		return tool.CallIDFromContext(ctx), nil
	})
	reg, err := tool.NewRegistry(echo)
	if err != nil {
		t.Fatal(err)
	}
	results := tool.ExecuteCalls(context.Background(), reg, []schema.ToolCall{
		{ID: "call-1", Name: "echo_id", Arguments: json.RawMessage(`{}`)},
		{ID: "call-2", Name: "echo_id", Arguments: json.RawMessage(`{}`)},
		{Name: "echo_id", Arguments: json.RawMessage(`{}`)},
	})
	for i, want := range []string{`"call-1"`, `"call-2"`, `""`} {
		if results[i].Err != nil || string(results[i].Output) != want {
			t.Errorf("call %d: output %s err %v, want %s", i, results[i].Output, results[i].Err, want)
		}
	}
}

func TestPanicError_MessageAndUnwrap(t *testing.T) {
	t.Parallel()
	pe := &tool.PanicError{Tool: "bomb", Value: "index out of range"}
	if got, want := pe.Error(), `tool "bomb" panicked: index out of range`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if pe.Unwrap() != nil {
		t.Fatalf("Unwrap() = %v, want nil for a non-error value", pe.Unwrap())
	}
	if !errors.Is(pe, tool.ErrPanic) {
		t.Fatal("errors.Is(pe, ErrPanic) = false")
	}

	inner := errors.New("inner")
	wrapped := &tool.PanicError{Tool: "bomb", Value: inner}
	if err := wrapped.Unwrap(); err == nil || err.Error() != "inner" || !errors.Is(wrapped, inner) {
		t.Fatalf("Unwrap() = %v, want the panic error", wrapped.Unwrap())
	}
	if got, want := wrapped.Error(), `tool "bomb" panicked: inner`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
