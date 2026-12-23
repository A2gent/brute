package cursorcli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestCursorChildrenCarryTheBruteSessionID(t *testing.T) {
	t.Setenv(llm.SessionIDEnv, "stale")
	dir := t.TempDir()
	seen, executable := filepath.Join(dir, "seen"), filepath.Join(dir, "cli")
	script := `#!/bin/sh
sh -c 'printf "%s\n" "${A2GENT_SESSION_ID-unset}"' >> ` + seen + `
echo '{"type":"result","subtype":"success","result":"ok","session_id":"c1"}'
`
	if err := os.WriteFile(executable, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	client := NewClientWithOptions("auto", Options{Executable: executable, WorkDir: dir})
	request := &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}}
	ctx := context.WithValue(t.Context(), "session_id", "brute-1")
	if _, err := client.Chat(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ChatStream(ctx, request, func(llm.StreamEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Chat(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(seen)
	if got := strings.Fields(string(data)); !slices.Equal(got, []string{"brute-1", "brute-1", "unset"}) {
		t.Fatalf("session IDs seen by the children = %q", got)
	}
}
