package tool

import "context"

type callIDKey struct{}

// WithCallID returns a context carrying the ID of the tool call being
// executed. ExecuteCalls sets it for every call, so a tool, or a wrapper
// such as observability.InstrumentTool, can read it with CallIDFromContext.
func WithCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callIDKey{}, id)
}

// CallIDFromContext returns the tool call ID set by WithCallID, or "".
func CallIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(callIDKey{}).(string)
	return id
}
