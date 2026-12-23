package antigravitycli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestAgyChildrenCarryTheBruteSessionIDAndAreNotReusedAcrossSessions(t *testing.T) {
	defer ClosePersistentProcesses()
	t.Setenv(llm.SessionIDEnv, "stale")
	seen := filepath.Join(t.TempDir(), "seen")
	writeFakeAgy(t, `sh -c 'printf "%s\n" "${A2GENT_SESSION_ID-unset}"' >> `+seen+`
echo '{"event":"init","conversation_id":"c1","init":{"model":"gemini-4-hydrogen-medium"}}'
answer='{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"OK","usage":{"input_tokens":1,"output_tokens":1}}}'
case "$*" in *--print*) echo "$answer"; exit 0;; esac
while IFS= read -r line; do echo "$answer"; done
`)
	run := func(session string, persistent bool, cursor string) string {
		t.Helper()
		client := NewClientWithOptions("gemini-4-hydrogen", Options{WorkDir: "/tmp", Identity: "id", Persistent: persistent})
		ctx := context.Background()
		if session != "" {
			ctx = context.WithValue(ctx, "session_id", session)
		}
		resp, err := client.ChatStream(ctx, &llm.ChatRequest{SessionID: "shared-epoch", Messages: []llm.Message{{Role: "user", Content: "hi"}}, ProviderSessionCursor: cursor}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return "id|" + resp.ProviderSessionCursor
	}
	cursor := run("brute-1", true, "")
	cursor = run("brute-1", true, cursor)
	run("brute-2", true, cursor)
	run("brute-3", false, "")
	run("", false, "")
	data, _ := os.ReadFile(seen)
	if got := strings.Fields(string(data)); !slices.Equal(got, []string{"brute-1", "brute-2", "brute-3", "unset"}) {
		t.Fatalf("session IDs seen by the children = %q", got)
	}
}
