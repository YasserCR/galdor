package observability

import "context"

type agentCtxKey struct{}

// WithAgentName returns a context naming the agent the work belongs to.
// Provider and tool spans started under it carry gen_ai.agent.name, as
// do their metrics. TraceHooks with AsAgent sets it for the run.
func WithAgentName(ctx context.Context, name string) context.Context {
	if name == "" {
		return ctx
	}
	return context.WithValue(ctx, agentCtxKey{}, name)
}

func agentFromContext(ctx context.Context) string {
	name, _ := ctx.Value(agentCtxKey{}).(string)
	return name
}
