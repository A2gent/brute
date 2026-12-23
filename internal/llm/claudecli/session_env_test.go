package claudecli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func sessionEnvFixture(t *testing.T) (Options, func() []string) {
	t.Helper()
	t.Setenv(llm.SessionIDEnv, "stale")
	opts, dir := persistentFixture(t)
	seen := filepath.Join(dir, "seen")
	script, err := os.ReadFile(opts.Executable)
	if err != nil {
		t.Fatal(err)
	}
	child := "#!/bin/sh\nsh -c 'printf \"%s\\n\" \"${A2GENT_SESSION_ID-unset}\"' >> \"$SEEN\"\n"
	if err := os.WriteFile(opts.Executable, []byte(strings.Replace(string(script), "#!/bin/sh\n", child, 1)), 0755); err != nil {
		t.Fatal(err)
	}
	opts.Environment = append(opts.Environment, "SEEN="+seen)
	return opts, func() []string {
		data, _ := os.ReadFile(seen)
		return strings.Fields(string(data))
	}
}

func sessionContext(t *testing.T, sessionID string) context.Context {
	return context.WithValue(t.Context(), "session_id", sessionID)
}

func TestCLIChildrenCarryTheBruteSessionID(t *testing.T) {
	message := []llm.Message{{Role: "user", Content: "hello"}}
	for name, persistent := range map[string]bool{"persistent": true, "spawn": false} {
		t.Run(name, func(t *testing.T) {
			opts, seen := sessionEnvFixture(t)
			t.Setenv("AAGENT_CLAUDE_CLI_PERSISTENT", map[bool]string{true: "1", false: "0"}[persistent])
			opts.Persistent = persistent
			req := &llm.ChatRequest{SessionID: opts.WorkDir + "-epoch", Messages: message}
			t.Cleanup(func() { closePersistentSession(opts, req.SessionID) })
			client := NewClientWithOptions("sonnet", opts)
			if _, err := client.ChatStream(sessionContext(t, "brute-1"), req, nil); err != nil {
				t.Fatal(err)
			}
			_, _ = client.Chat(sessionContext(t, "brute-2"), &llm.ChatRequest{Messages: message})
			_, _ = client.Chat(t.Context(), &llm.ChatRequest{Messages: message})
			if got := seen(); !slices.Equal(got, []string{"brute-1", "brute-2", "unset"}) {
				t.Fatalf("session IDs seen by the children = %q", got)
			}
		})
	}
}

func TestPersistentProcessIsNotReusedByAnotherBruteSession(t *testing.T) {
	opts, seen := sessionEnvFixture(t)
	req := &llm.ChatRequest{SessionID: opts.WorkDir + "-shared-epoch", Messages: []llm.Message{{Role: "user", Content: "hello"}}}
	t.Cleanup(func() { closePersistentSession(opts, req.SessionID) })
	for i, step := range []struct {
		session string
		reused  bool
	}{{"brute-1", false}, {"brute-1", true}, {"brute-2", false}, {"brute-2", true}, {"brute-1", false}} {
		resp, err := NewClientWithOptions("sonnet", opts).ChatStream(sessionContext(t, step.session), req, nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.TimingMetadata["llm_process_reused"] != step.reused {
			t.Fatalf("step %d: reused = %v, want %v", i, resp.TimingMetadata["llm_process_reused"], step.reused)
		}
		req.ProviderSessionCursor = resp.ProviderSessionCursor
	}
	if got := seen(); !slices.Equal(got, []string{"brute-1", "brute-2", "brute-1"}) {
		t.Fatalf("session IDs seen by the children = %q", got)
	}
}

func TestSidecarEnvironmentCarriesTheBruteSessionID(t *testing.T) {
	client := NewClientWithOptions("sonnet", Options{Environment: []string{"A=1", llm.SessionIDEnv + "=stale"}}).forInvocation(sessionContext(t, "brute-1"))
	if got := environmentToMap(optionsCommandEnv(client.options))[llm.SessionIDEnv]; got != "brute-1" {
		t.Fatalf("sidecar session ID = %q", got)
	}
	confined := client.forInvocation(WithMCPOnly(sessionContext(t, "relay"), t.TempDir()))
	if !confined.options.MCPOnly || !slices.Contains(confined.commandEnv(), llm.SessionIDEnv+"=relay") {
		t.Fatalf("confined invocation env = %q", confined.commandEnv())
	}
}
