//go:build !windows

package claudecli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

func killedCLIFixture(t *testing.T, persistent bool, killedRuns, signal string) (Options, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	script := `#!/bin/sh
printf 'spawn\n' >> "$DIR/trace"
prev=
for arg in "$@"; do
 printf '%s\n' "$arg" >> "$DIR/trace"
 [ "$prev" = --append-system-prompt-file ] && { printf '%s' "$arg" > "$DIR/prompt_path"; cat "$arg" > "$DIR/prompt"; }
 prev=$arg
done
printf '{"type":"system","subtype":"init","session_id":"cursor"}\n'
[ -n "$KILL_BEFORE_READ" ] && [ "$(grep -c '^spawn$' "$DIR/trace")" -le "$KILLED_RUNS" ] && exit 143
IFS= read -r line || true
printf '%s\n' "$line" >> "$DIR/inputs"
if [ "$(grep -c '^spawn$' "$DIR/trace")" -le "$KILLED_RUNS" ]; then
 if [ -z "$SILENT" ]; then
  printf '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":10,"output_tokens":1}}}}\n'
  printf '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"first"}}}\n'
  printf '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"first"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep 1"}}]}}\n'
 fi
 [ "$SIGNAL" = exit143 ] && exit 143
 kill -s "$SIGNAL" $$
fi
printf '{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":" second"}]}}\n'
printf '{"type":"result","subtype":"success","result":" second","session_id":"cursor","usage":{"input_tokens":5,"output_tokens":2}}\n'
[ -n "$KILL_AFTER_RESULT" ] && exit 143
exit 0
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AAGENT_CLAUDE_CLI_PERSISTENT", map[bool]string{true: "1", false: "0"}[persistent])
	return Options{Executable: path, WorkDir: dir, Identity: "identity",
		Environment: append(os.Environ(), "DIR="+dir, "KILLED_RUNS="+killedRuns, "SIGNAL="+signal)}, dir
}

func readFixture(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestExternallyKilledCLIResumesOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		persistent bool
		signal     string
	}{
		"persistent exit 143": {true, "exit143"},
		"persistent SIGKILL":  {true, "KILL"},
		"spawn SIGTERM":       {false, "TERM"},
	} {
		t.Run(name, func(t *testing.T) {
			opts, dir := killedCLIFixture(t, tc.persistent, "1", tc.signal)
			t.Cleanup(func() { closePersistentSession(NewClientWithOptions("sonnet", opts).options, dir) })
			var warned, interrupted bool
			resp, err := NewClientWithOptions("sonnet", opts).ChatStream(t.Context(), &llm.ChatRequest{
				SessionID: dir, SystemPrompt: "secret-system-text",
				Messages: []llm.Message{{Role: "user", Content: "original-request"}},
			}, func(ev llm.StreamEvent) error {
				warned = warned || ev.RuntimeStatus == "cli_killed"
				interrupted = interrupted || (ev.Type == llm.StreamEventToolOutput && ev.ToolCallID == "t1" && ev.ToolIsError)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Content != "first second" || resp.Usage.InputTokens != 15 || resp.Usage.OutputTokens != 3 {
				t.Fatalf("both attempts must be merged: %q %+v", resp.Content, resp.Usage)
			}
			if !warned || !interrupted {
				t.Fatalf("warned=%v interrupted=%v", warned, interrupted)
			}
			trace, inputs := readFixture(t, dir, "trace"), readFixture(t, dir, "inputs")
			if strings.Count(trace, "spawn\n") != 2 || !strings.Contains(trace, "--resume\ncursor") {
				t.Fatal(trace)
			}
			if strings.Count(inputs, "original-request") != 1 || !strings.Contains(inputs, "killed by another process") {
				t.Fatalf("resume must not replay the request: %s", inputs)
			}
			if strings.Contains(trace, "secret-system-text") || strings.Contains(trace, "original-request") {
				t.Fatalf("prompt visible in argv: %s", trace)
			}
			if !strings.Contains(readFixture(t, dir, "prompt"), "secret-system-text") {
				t.Fatal("system prompt file was not delivered")
			}
		})
	}
}

func TestExternallyKilledCLIBeforeOutputRepeatsRequest(t *testing.T) {
	opts, dir := killedCLIFixture(t, true, "1", "TERM")
	opts.Environment = append(opts.Environment, "SILENT=1")
	t.Cleanup(func() { closePersistentSession(NewClientWithOptions("sonnet", opts).options, dir) })
	if _, err := NewClientWithOptions("sonnet", opts).ChatStream(t.Context(), &llm.ChatRequest{
		SessionID: dir, Messages: []llm.Message{{Role: "user", Content: "original-request"}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if inputs := readFixture(t, dir, "inputs"); strings.Count(inputs, "original-request") != 2 {
		t.Fatal(inputs)
	}
}

func TestExternallyKilledTwiceReportsCause(t *testing.T) {
	opts, dir := killedCLIFixture(t, true, "9", "exit143")
	_, err := NewClientWithOptions("sonnet", opts).ChatStream(t.Context(), &llm.ChatRequest{
		SessionID: dir, Messages: []llm.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil || !llm.IsUnsafeForRetry(err) || !strings.Contains(err.Error(), "killed by another process on this machine (exit status 143)") {
		t.Fatal(err)
	}
	if trace := readFixture(t, dir, "trace"); strings.Count(trace, "spawn\n") != 2 {
		t.Fatal(trace)
	}
	if _, err := os.Stat(readFixture(t, dir, "prompt_path")); !os.IsNotExist(err) {
		t.Fatalf("prompt file must be removed with the process: %v", err)
	}
}

func TestOwnCancellationDoesNotResume(t *testing.T) {
	opts, dir := persistentFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	_, err := NewClientWithOptions("sonnet", opts).ChatStream(ctx, &llm.ChatRequest{
		SessionID: dir, Messages: []llm.Message{{Role: "user", Content: "ok"}},
	}, func(ev llm.StreamEvent) error { cancel(); return nil })
	if err == nil {
		t.Fatal("expected cancellation")
	}
	if trace := readFixture(t, dir, "trace"); strings.Count(trace, "spawn\n") != 1 {
		t.Fatal(trace)
	}
}

func TestKillAfterResultKeepsCompletedTurn(t *testing.T) {
	opts, dir := killedCLIFixture(t, false, "0", "TERM")
	opts.Environment = append(opts.Environment, "KILL_AFTER_RESULT=1")
	resp, err := NewClientWithOptions("sonnet", opts).ChatStream(t.Context(), &llm.ChatRequest{
		SessionID: dir, Messages: []llm.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil || resp.Content != "second" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if trace := readFixture(t, dir, "trace"); strings.Count(trace, "spawn\n") != 1 {
		t.Fatal(trace)
	}
}

func TestKillDuringPromptWriteRepeatsRequest(t *testing.T) {
	opts, dir := killedCLIFixture(t, true, "1", "TERM")
	opts.Environment = append(opts.Environment, "KILL_BEFORE_READ=1")
	t.Cleanup(func() { closePersistentSession(NewClientWithOptions("sonnet", opts).options, dir) })
	resp, err := NewClientWithOptions("sonnet", opts).ChatStream(t.Context(), &llm.ChatRequest{
		SessionID: dir, Messages: []llm.Message{{Role: "user", Content: strings.Repeat("x", 400_000)}},
	}, nil)
	if err != nil || resp.TimingMetadata["llm_transport"] != "cli_persistent" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestOwnCloseDoesNotResume(t *testing.T) {
	opts, dir := persistentFixture(t)
	client := NewClientWithOptions("sonnet", opts)
	time.AfterFunc(500*time.Millisecond, func() { closePersistentSession(client.options, dir) })
	_, err := client.ChatStream(t.Context(), &llm.ChatRequest{
		SessionID: dir, Messages: []llm.Message{{Role: "user", Content: "hang"}},
	}, nil)
	var killed *killedError
	if err == nil || errors.As(err, &killed) {
		t.Fatalf("own close must not look like an external kill: %v", err)
	}
	if trace := readFixture(t, dir, "trace"); strings.Count(trace, "spawn\n") != 1 {
		t.Fatal(trace)
	}
}
