package claudecli

import (
	"context"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

func TestMCPToolTimeoutUsesShortestCLILimit(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		want time.Duration
	}{
		{"defaults", optionsCommandEnv(Options{Environment: []string{"FOO=bar"}}), 10 * time.Minute},
		{"lower tool timeout wins", optionsCommandEnv(Options{Environment: []string{"MCP_TOOL_TIMEOUT=120000"}}), 2 * time.Minute},
		{"lower idle timeout wins", optionsCommandEnv(Options{Environment: []string{"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT=90000"}}), 90 * time.Second},
		{"disabled idle timeout is ignored", optionsCommandEnv(Options{Environment: []string{"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT=0", "MCP_TOOL_TIMEOUT=1234"}}), 1234 * time.Millisecond},
		{"last value wins", []string{"MCP_TOOL_TIMEOUT=1000", "MCP_TOOL_TIMEOUT=5000"}, 5 * time.Second},
		{"unknown", []string{"MCP_TOOL_TIMEOUT=abc"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mcpToolTimeout(tc.env); got != tc.want {
				t.Fatalf("mcpToolTimeout = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMCPBridgeInvocationPassesToolTimeoutToHook(t *testing.T) {
	var got time.Duration
	client := NewClientWithOptions("claude-sonnet-4-5", Options{
		Environment: []string{"MCP_TOOL_TIMEOUT=120000"},
		MCPBridge: func(ctx context.Context, sessionID string) (string, func(), error) {
			got, _ = llm.MCPToolTimeout(ctx)
			return `{"mcpServers":{"a2gent":{"type":"http"}}}`, func() {}, nil
		},
	})
	inv := client.newMCPBridgeInvocation(context.WithValue(context.Background(), "session_id", "sess-1"))
	defer inv.revoke()
	if got != 2*time.Minute {
		t.Fatalf("hook timeout = %v, want 2m", got)
	}
}
