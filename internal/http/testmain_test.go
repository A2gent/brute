package http

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/storage"
)

const claudeCLIPathEnv = "AAGENT_CLAUDE_CLI_PATH"

var (
	inheritedClaudeCLIPath  = os.Getenv(claudeCLIPathEnv)
	inheritedTypesafeAPIKey = os.Getenv("TYPESAFE_API_KEY")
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

	if err := os.Setenv("AAGENT_DATA_PATH", filepath.Join(testDir, "data")); err != nil {
		fmt.Fprintf(os.Stderr, "set isolated HTTP test data path: %v\n", err)
		_ = os.RemoveAll(testDir)
		os.Exit(1)
	}

	if err := installFakeClaudeCLI(testDir); err != nil {
		fmt.Fprintf(os.Stderr, "install fake Claude CLI: %v\n", err)
		_ = os.RemoveAll(testDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(testDir)
	os.Exit(code)
}

func installFakeClaudeCLI(dir string) error {
	path := filepath.Join(dir, "claude")
	script := "#!/bin/sh\necho 'fake Claude CLI: tests must not run the real one' >&2\nexit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		return err
	}
	return os.Setenv(claudeCLIPathEnv, path)
}

// useRealClaudeCLI undoes the package-wide fake for opt-in live tests.
func useRealClaudeCLI(t *testing.T) {
	t.Helper()
	t.Setenv(claudeCLIPathEnv, inheritedClaudeCLIPath)
}

// Tests run by an agent that is itself a host child inherit the variables its
// parent set at spawn; they turn the test server into a child (no recurring
// jobs, a stale prompt fingerprint that restarts fake warm runtimes forever),
// send its LLM requests to the parent's proxy and paid providers, or let tests
// write into the parent's real skills folder.
// The Docker relay child helper needs its bootstrap env, so it is left as is.
func clearInheritedChildRuntimeEnv() {
	if os.Getenv("T237_MCP_CHILD") == "1" {
		return
	}
	keys := append([]string{storage.ChildRuntimeEnv, parentAgentToolsURLEnv, hostParentPIDEnv, "AAGENT_SYSTEM_PROMPT",
		"A2GENT_PARENT_PROXY_URL", "A2GENT_PARENT_PROXY_KEY", "LM_STUDIO_BASE_URL", "TYPESAFE_API_KEY",
		skillsFolderSettingKey, syncDisabledToolsFromEnvSettingKey}, inheritedPromptSettingKeys...)
	for _, def := range config.SupportedProviders() {
		keys = append(keys, strings.ToUpper(string(def.Type))+"_BASE_URL")
	}
	for _, key := range keys {
		_ = os.Unsetenv(key)
	}
}
