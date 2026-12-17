package llm

import (
	"context"
	"time"
)

type mcpToolTimeoutKey struct{}

func WithMCPToolTimeout(ctx context.Context, timeout time.Duration) context.Context {
	if timeout <= 0 {
		return ctx
	}
	return context.WithValue(ctx, mcpToolTimeoutKey{}, timeout)
}

func MCPToolTimeout(ctx context.Context) (time.Duration, bool) {
	timeout, ok := ctx.Value(mcpToolTimeoutKey{}).(time.Duration)
	return timeout, ok && timeout > 0
}
