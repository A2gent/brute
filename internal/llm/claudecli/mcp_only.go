package claudecli

import (
	"context"

	"github.com/A2gent/brute/internal/llm"
)

type mcpOnlyContextKey struct{}

// WithMCPOnly confines a proxied child invocation to its reverse MCP bridge.
// The context follows fallback nodes without changing shared provider clients.
func WithMCPOnly(ctx context.Context, workDir string) context.Context {
	return context.WithValue(ctx, mcpOnlyContextKey{}, workDir)
}

func (c *Client) forInvocation(ctx context.Context) *Client {
	opts := c.options
	opts.sessionID = llm.SessionIDFromContext(ctx)
	if workDir, ok := ctx.Value(mcpOnlyContextKey{}).(string); ok {
		opts.MCPOnly = true
		opts.WorkDir = workDir
		return NewClientWithOptions(c.model, opts)
	}
	return &Client{model: c.model, options: opts}
}
