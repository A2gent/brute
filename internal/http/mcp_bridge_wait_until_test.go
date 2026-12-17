package http

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

func TestMCPBridgeToolBudgetStaysBelowClientTimeout(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		60 * time.Second:  50 * time.Second,
		180 * time.Second: 162 * time.Second,
		600 * time.Second: 540 * time.Second,
	}
	for timeout, want := range cases {
		if got := mcpBridgeToolBudget(timeout); got != want {
			t.Fatalf("budget(%v) = %v, want %v", timeout, got, want)
		}
	}
}

func TestMCPBridgeWaitUntilReturnsBeforeClientTimeout(t *testing.T) {
	server := newMCPBridgeTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	cfgJSON, revoke, err := server.claudecliMCPBridgeHook(llm.WithMCPToolTimeout(context.Background(), 13*time.Second), sess.ID)
	if err != nil {
		t.Fatalf("hook: %v", err)
	}
	defer revoke()
	var cfg struct {
		MCPServers map[string]struct {
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	token := strings.TrimPrefix(cfg.MCPServers["a2gent"].Headers["Authorization"], "Bearer ")

	start := time.Now()
	code, resp := serveMCPBridge(t, server, newMCPBridgeRequest(t, sess.ID, token,
		mcpBridgeRPC(t, 1, "tools/call", map[string]interface{}{"name": "wait_until", "arguments": map[string]interface{}{
			"command":          "echo not yet; exit 1",
			"interval_seconds": 1,
			"timeout_seconds":  600,
		}})))
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if elapsed := time.Since(start); elapsed >= 13*time.Second {
		t.Fatalf("wait_until returned after %v, past the 13s MCP timeout", elapsed)
	}
	text, isError := mcpBridgeCallResultText(t, resp)
	if isError || !strings.Contains(text, "Status: pending") || !strings.Contains(text, "not yet") {
		t.Fatalf("expected non-error pending result, got %q (error=%v)", text, isError)
	}
}
