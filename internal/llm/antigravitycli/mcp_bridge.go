package antigravitycli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/logging"
)

const (
	BridgeURLEnv          = "A2GENT_MCP_BRIDGE_URL"
	BridgeTokenEnv        = "A2GENT_MCP_BRIDGE_TOKEN"
	StdioBridgeSubcommand = "mcp-stdio-bridge"
	mcpServerName         = "a2gent"
	registerTimeout       = 30 * time.Second
)

// MCPBridgeHook returns the shared bridge JSON ({"mcpServers":{"a2gent":{url,headers}}})
// and a revoke callback tied to one CLI invocation.
type MCPBridgeHook func(ctx context.Context, sessionID string) (configJSON string, revoke func(), err error)

type mcpBridgeInvocation struct {
	env    []string
	revoke func()
}

// agy reads MCP servers only from the global ~/.gemini/config/mcp_config.json
// and does not expand ${VAR} in HTTP headers there. Stdio servers do inherit
// the env of each agy run, so a stable stdio proxy entry is registered once and
// every run passes its own bridge URL and token through env.
var registered sync.Map

func (c *Client) newMCPBridgeInvocation(ctx context.Context, agyPath string) mcpBridgeInvocation {
	inv := mcpBridgeInvocation{revoke: func() {}}
	if c.options.MCPBridge == nil {
		return inv
	}
	sessionID, _ := ctx.Value("session_id").(string)
	if sessionID = strings.TrimSpace(sessionID); sessionID == "" {
		return inv
	}
	if err := c.ensureMCPServerRegistered(ctx, agyPath); err != nil {
		logging.Warn("Antigravity MCP bridge registration failed, continuing without bridge: %v", err)
		return inv
	}
	configJSON, revoke, err := c.options.MCPBridge(ctx, sessionID)
	if revoke == nil {
		revoke = func() {}
	}
	if err != nil || strings.TrimSpace(configJSON) == "" {
		revoke()
		if err != nil {
			logging.Warn("MCP bridge config failed, continuing without bridge: %v", err)
		}
		return inv
	}
	url, token, err := parseBridgeConfig(configJSON)
	if err != nil {
		revoke()
		logging.Warn("MCP bridge config invalid, continuing without bridge: %v", err)
		return inv
	}
	inv.env = []string{BridgeURLEnv + "=" + url, BridgeTokenEnv + "=" + token}
	inv.revoke = revoke
	return inv
}

func (c *Client) ensureMCPServerRegistered(ctx context.Context, agyPath string) error {
	command := c.options.BridgeCommand
	if len(command) == 0 {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		command = []string{exe, StdioBridgeSubcommand}
	}
	key := agyPath + "\x00" + strings.Join(command, "\x00")
	if _, ok := registered.Load(key); ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, registerTimeout)
	defer cancel()
	args := append([]string{"mcp", "add", mcpServerName, "--"}, command...)
	if out, err := exec.CommandContext(ctx, agyPath, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("agy mcp add: %w: %s", err, strings.TrimSpace(string(out)))
	}
	registered.Store(key, struct{}{})
	return nil
}

func parseBridgeConfig(configJSON string) (string, string, error) {
	var payload struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(configJSON), &payload); err != nil {
		return "", "", err
	}
	server, ok := payload.MCPServers[mcpServerName]
	if !ok || strings.TrimSpace(server.URL) == "" {
		return "", "", fmt.Errorf("mcp bridge config has no %s server url", mcpServerName)
	}
	token := strings.TrimSpace(strings.TrimPrefix(server.Headers["Authorization"], "Bearer "))
	if token == "" {
		return "", "", fmt.Errorf("mcp bridge config has no bearer token")
	}
	return server.URL, token, nil
}
