package antigravitycli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

func TestSessionCursorScopingAndResume(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	cA := NewClientWithOptions("gemini-4-neon-medium", Options{WorkDir: dirA, Identity: "antigravity:id1"})
	cB := NewClientWithOptions("gemini-4-neon-medium", Options{WorkDir: dirB, Identity: "antigravity:id1"})

	cursor := cA.sessionCursor("gemini-4-neon-medium", "conv-123")
	if cursor == "" {
		t.Fatal("expected non-empty cursor")
	}
	if got := cA.resumeConversationID("gemini-4-neon-medium", cursor); got != "conv-123" {
		t.Fatalf("resumeConversationID = %q, want conv-123", got)
	}
	if got := cA.resumeConversationID("gemini-4-neon-medium", "antigravity:id1|"+cursor); got != "conv-123" {
		t.Fatalf("bound resumeConversationID = %q, want conv-123", got)
	}
	if got := cA.resumeConversationID("gemini-4-hydrogen-medium", cursor); got != "" {
		t.Fatalf("model change must invalidate cursor, got %q", got)
	}
	if got := cB.resumeConversationID("gemini-4-neon-medium", cursor); got != "" {
		t.Fatalf("workdir change must invalidate cursor, got %q", got)
	}
	if got := cA.sessionCursor("gemini-4-neon-medium", "--bad"); got != "" {
		t.Fatalf("flag-like conversation id must be rejected, got %q", got)
	}
	noPersist := NewClientWithOptions("gemini-4-neon-medium", Options{WorkDir: dirA, NoSessionPersistence: true})
	if got := noPersist.sessionCursor("gemini-4-neon-medium", "conv-123"); got != "" {
		t.Fatalf("NoSessionPersistence must disable cursor, got %q", got)
	}
}

func TestChatSpawnResumesConversationAndFallsBackOnNotFound(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.log")
	writeFakeAgy(t, `printf '%s\n---\n' "$*" >> `+argsFile+`
if printf '%s' "$*" | grep -q -- '--conversation missing-conv'; then
  echo '{"event":"result","result":{"conversation_id":"missing-conv","status":"ERROR","error":"conversation \"missing-conv\" not found"}}'
  exit 1
fi
echo '{"event":"init","conversation_id":"fresh-conv","init":{"model":"gemini-4-hydrogen-medium"}}'
echo '{"event":"step_update","step_update":{"conversation_id":"fresh-conv","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"ok","usage":{"input_tokens":20,"output_tokens":5,"cache_read_tokens":80}}}'
echo '{"event":"result","result":{"conversation_id":"fresh-conv","status":"SUCCESS","response":"ok","usage":{"input_tokens":200,"output_tokens":50,"cache_read_tokens":800}}}'
`)

	client := NewClientWithOptions("gemini-4-hydrogen", Options{WorkDir: t.TempDir()})
	stored := "antigravity:id|" + client.sessionCursor("gemini-4-hydrogen-medium", "missing-conv")
	resp, err := client.ChatStream(context.Background(), &llm.ChatRequest{
		SystemPrompt:          "SYSTEM_MARKER",
		Messages:              []llm.Message{{Role: "user", Content: "DELTA_ONLY"}},
		ProviderSessionCursor: stored,
		FullMessages: func() []llm.Message {
			return []llm.Message{
				{Role: "user", Content: "EARLIER_TURN"},
				{Role: "assistant", Content: "EARLIER_REPLY"},
				{Role: "user", Content: "DELTA_ONLY"},
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.ResponseID != "fresh-conv" || resp.ProviderSessionCursor == "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp.Usage.InputTokens != 100 || resp.Usage.CachedInputTokens != 80 || resp.Usage.OutputTokens != 5 {
		t.Fatalf("expected per-step turn usage, got %+v", resp.Usage)
	}

	rawArgs, _ := os.ReadFile(argsFile)
	runs := strings.Split(strings.TrimSpace(string(rawArgs)), "\n---\n")
	if len(runs) != 2 {
		t.Fatalf("expected 2 runs (resume + fallback), got %d:\n%s", len(runs), rawArgs)
	}
	if !strings.Contains(runs[0], "--conversation missing-conv") || strings.Contains(runs[0], "SYSTEM_MARKER") || !strings.Contains(runs[0], "DELTA_ONLY") {
		t.Fatalf("first run should resume with delta prompt:\n%s", runs[0])
	}
	if strings.Contains(runs[1], "--conversation") || !strings.Contains(runs[1], "SYSTEM_MARKER") || !strings.Contains(runs[1], "EARLIER_TURN") {
		t.Fatalf("second run should retry fresh with full transcript:\n%s", runs[1])
	}
}

func TestChatPersistentReusesProcessAndReportsPerTurnUsage(t *testing.T) {
	defer ClosePersistentProcesses()

	tmp := t.TempDir()
	spawnsFile := filepath.Join(tmp, "spawns.log")
	stdinFile := filepath.Join(tmp, "stdin.log")
	writeFakeAgy(t, `if [ "$1" = "mcp" ]; then exit 0; fi
echo "$$:$*" >> `+spawnsFile+`
echo '{"event":"init","conversation_id":"conv-p1","init":{"model":"gemini-4-hydrogen-medium"}}'
turn=0
while IFS= read -r line; do
  turn=$((turn + 1))
  printf '%s\n' "$line" >> `+stdinFile+`
  if [ "$turn" -eq 1 ]; then
    echo '{"event":"step_update","step_update":{"conversation_id":"conv-p1","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"FIRST","usage":{"input_tokens":100,"output_tokens":10,"cache_read_tokens":0}}}'
    echo '{"event":"result","result":{"conversation_id":"conv-p1","status":"SUCCESS","response":"FIRST","usage":{"input_tokens":100,"output_tokens":10,"cache_read_tokens":0}}}'
  else
    echo '{"event":"step_update","step_update":{"conversation_id":"conv-p1","step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"SECOND","usage":{"input_tokens":20,"output_tokens":5,"cache_read_tokens":90}}}'
    echo '{"event":"result","result":{"conversation_id":"conv-p1","status":"SUCCESS","response":"SECOND","usage":{"input_tokens":120,"output_tokens":15,"cache_read_tokens":90}}}'
  fi
done
`)

	revoked := 0
	client := NewClientWithOptions("gemini-4-hydrogen", Options{
		WorkDir:               t.TempDir(),
		Identity:              "antigravity:test",
		Persistent:            true,
		PersistentIdleTimeout: 5 * time.Second,
		BridgeCommand:         []string{"/bin/true"},
		MCPBridge: func(ctx context.Context, sessionID string) (string, func(), error) {
			return `{"mcpServers":{"a2gent":{"url":"http://127.0.0.1:1/mcp","headers":{"Authorization":"Bearer tok"}}}}`, func() { revoked++ }, nil
		},
	})

	ctx := context.WithValue(context.Background(), "session_id", "sess-p1")
	resp1, err := client.ChatStream(ctx, &llm.ChatRequest{
		SessionID:    "sess-p1",
		SystemPrompt: "SYS_PROMPT",
		Messages:     []llm.Message{{Role: "user", Content: "hello"}},
	}, nil)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if resp1.Content != "FIRST" || resp1.ProviderSessionCursor == "" || resp1.Model != "gemini-4-hydrogen-medium" {
		t.Fatalf("turn 1 unexpected response: %+v", resp1)
	}
	if revoked != 0 {
		t.Fatalf("bridge revoked too early: %d", revoked)
	}

	resp2, err := client.ChatStream(ctx, &llm.ChatRequest{
		SessionID:             "sess-p1",
		SystemPrompt:          "SYS_PROMPT",
		Messages:              []llm.Message{{Role: "user", Content: "follow-up"}},
		ProviderSessionCursor: "antigravity:test|" + resp1.ProviderSessionCursor,
	}, nil)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if resp2.Content != "SECOND" || resp2.Model != "gemini-4-hydrogen-medium" {
		t.Fatalf("turn 2 unexpected response: %+v", resp2)
	}
	if resp2.Usage.InputTokens != 110 || resp2.Usage.CachedInputTokens != 90 || resp2.Usage.OutputTokens != 5 {
		t.Fatalf("turn 2 usage should be per-turn delta, got %+v", resp2.Usage)
	}

	spawnsRaw, _ := os.ReadFile(spawnsFile)
	spawns := strings.Split(strings.TrimSpace(string(spawnsRaw)), "\n")
	if len(spawns) != 1 {
		t.Fatalf("expected 1 persistent process spawn across 2 turns, got %d:\n%s", len(spawns), spawnsRaw)
	}
	if !strings.Contains(spawns[0], "--input-format stream-json") {
		t.Fatalf("expected stream-json input flag, got: %s", spawns[0])
	}

	stdinRaw, _ := os.ReadFile(stdinFile)
	lines := strings.Split(strings.TrimSpace(string(stdinRaw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 stdin turns, got %d:\n%s", len(lines), stdinRaw)
	}
	if !strings.Contains(lines[0], "SYS_PROMPT") || strings.Contains(lines[1], "SYS_PROMPT") || !strings.Contains(lines[1], "follow-up") {
		t.Fatalf("unexpected stdin payloads:\n1: %s\n2: %s", lines[0], lines[1])
	}

	ClosePersistentProcesses()
	if revoked != 1 {
		t.Fatalf("expected bridge to be revoked once on close, got %d", revoked)
	}
}

func TestChatPersistentResumesConversationInFreshProcess(t *testing.T) {
	defer ClosePersistentProcesses()

	tmp := t.TempDir()
	spawnsFile := filepath.Join(tmp, "spawns.log")
	writeFakeAgy(t, `echo "$*" >> `+spawnsFile+`
echo '{"event":"init","conversation_id":"conv-resumed","init":{"model":"gemini-4-hydrogen-medium"}}'
while IFS= read -r line; do
  echo '{"event":"result","result":{"conversation_id":"conv-resumed","status":"SUCCESS","response":"RESUMED","usage":{"input_tokens":50,"output_tokens":5,"cache_read_tokens":40}}}'
done
`)

	client := NewClientWithOptions("gemini-4-hydrogen", Options{
		WorkDir:    t.TempDir(),
		Identity:   "antigravity:test",
		Persistent: true,
	})
	stored := "antigravity:test|" + client.sessionCursor("gemini-4-hydrogen-medium", "conv-resumed")
	resp, err := client.ChatStream(context.Background(), &llm.ChatRequest{
		SessionID:             "sess-resume",
		Messages:              []llm.Message{{Role: "user", Content: "continue"}},
		ProviderSessionCursor: stored,
	}, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.Content != "RESUMED" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	spawnsRaw, _ := os.ReadFile(spawnsFile)
	if !strings.Contains(string(spawnsRaw), "--conversation conv-resumed") {
		t.Fatalf("expected --conversation conv-resumed in persistent args, got: %s", spawnsRaw)
	}
}
