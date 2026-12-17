package antigravitycli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMCPToolTimeoutReadsAgyConfig(t *testing.T) {
	cases := []struct {
		name, config string
		want         time.Duration
	}{
		{"missing config uses agy default", "", defaultMCPToolTimeout},
		{"server without timeout uses agy default", `{"mcpServers":{"a2gent":{"command":"brute"}}}`, defaultMCPToolTimeout},
		{"server timeout", `{"mcpServers":{"a2gent":{"timeoutSeconds":600}}}`, 10 * time.Minute},
		{"wait_until override", `{"mcpServers":{"a2gent":{"timeoutSeconds":600,"tools":{"wait_until":{"timeoutSeconds":90}}}}}`, 90 * time.Second},
		{"other server ignored", `{"mcpServers":{"other":{"timeoutSeconds":30}}}`, defaultMCPToolTimeout},
		{"disabled timeout", `{"mcpServers":{"a2gent":{"timeoutSeconds":-1}}}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mcp_config.json")
			if tc.config != "" {
				if err := os.WriteFile(path, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			client := NewClientWithOptions("", Options{MCPConfigPath: path})
			if got := client.mcpToolTimeout(); got != tc.want {
				t.Fatalf("mcpToolTimeout = %v, want %v", got, tc.want)
			}
		})
	}
}
