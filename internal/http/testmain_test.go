package http

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/A2gent/brute/internal/storage"
)

func TestMain(m *testing.M) {
	runHostAgentHelperIfRequested()
	clearInheritedChildRuntimeEnv()
	testDir, err := os.MkdirTemp("", "aagent-http-tests-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create isolated HTTP test config directory: %v\n", err)
		os.Exit(1)
	}

	// Several HTTP handlers persist configuration. Isolate the entire package
	// so a new handler test can never fall through to the user's real config.
	if err := os.Setenv("AAGENT_CONFIG_PATH", filepath.Join(testDir, "config.json")); err != nil {
		fmt.Fprintf(os.Stderr, "set isolated HTTP test config path: %v\n", err)
		_ = os.RemoveAll(testDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(testDir)
	os.Exit(code)
}

// Tests run by an agent that is itself a host child inherit the variables its
// parent set at spawn; they turn the test server into a child (no recurring
// jobs, a stale prompt fingerprint that restarts fake warm runtimes forever).
// The Docker relay child helper needs its bootstrap env, so it is left as is.
func clearInheritedChildRuntimeEnv() {
	if os.Getenv("T237_MCP_CHILD") == "1" {
		return
	}
	keys := append([]string{storage.ChildRuntimeEnv, parentAgentToolsURLEnv, hostParentPIDEnv, "AAGENT_SYSTEM_PROMPT"}, inheritedPromptSettingKeys...)
	for _, key := range keys {
		_ = os.Unsetenv(key)
	}
}
