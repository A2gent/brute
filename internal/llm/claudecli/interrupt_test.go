//go:build !windows

package claudecli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

const interruptCursor = "identity|cursor"

const interruptCLIScript = `#!/bin/sh
D="$DIR"
echo "$$" >> "$D/pids"
ev() { printf '%s\n' "$1" >> "$D/events"; }
start_turn() {
 if [ -f "$D/gate_init" ]; then
  while [ ! -f "$D/release_init" ]; do sleep 0.01; done
 fi
 ev init
 printf '{"type":"system","subtype":"init","session_id":"cursor"}\n'
}
partial() {
 printf '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}}\n'
}
done_turn() {
 printf '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"done"}}}\n'
 printf '{"type":"result","subtype":"success","result":"done","session_id":"cursor"}\n'
}
start_tool() {
 perl -e 'setpgrp(0,0); open(my $f, ">", shift); print $f $$; close $f; exec @ARGV' "$D/tool_pid.tmp" sh -c "$TOOL_CMD" </dev/null >/dev/null 2>&1 &
 while [ ! -s "$D/tool_pid.tmp" ]; do sleep 0.01; done
 mv "$D/tool_pid.tmp" "$D/tool_pid"
 printf '{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep"}}]}}\n'
}
autonomous() {
 ( sleep 0.2; ev autonomous_init; printf '{"type":"system","subtype":"init","session_id":"cursor"}\n'; printf '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"AUTONOMOUS"}}}\n'; printf '{"type":"result","subtype":"success","result":"AUTONOMOUS","session_id":"cursor"}\n'; ev autonomous_done ) &
}
notification() {
 printf '{"type":"system","subtype":"init","session_id":"cursor"}\n'
 [ -n "$1" ] && printf '{"type":"assistant","message":{"id":"n1","role":"assistant","content":[{"type":"text","text":"%s"}]}}\n' "$1"
 printf '{"type":"result","subtype":"success","result":"%s","origin":{"kind":"task-notification"},"session_id":"cursor"}\n' "$1"
 ev notified
}
ack() {
 printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$1"
}
answer_interrupt() {
 id=$(printf '%s' "$1" | sed 's/.*"request_id":"\([^"]*\)".*/\1/')
 if [ -n "$SILENT" ]; then return; fi
 if [ -n "$DIE_ON_INTERRUPT" ]; then kill -KILL -- "-$$"; fi
 if [ -n "$LATE" ]; then
  printf '{"type":"result","subtype":"success","result":"late","session_id":"cursor"}\n'
  ack "$id"
  return
 fi
 if [ -n "$DRAIN_GATE" ]; then
  while [ ! -f "$D/release_ack" ]; do sleep 0.01; done
 fi
 if [ -n "$BAD_ACK" ]; then
  printf '{"type":"control_response","response":{"subtype":"error","request_id":"%s"}}\n' "$id"
  return
 fi
 ack "$id"
 if [ -n "$TERM_TOOL" ] && [ -f "$D/tool_pid" ]; then
  kill -TERM -- "-$(cat "$D/tool_pid")" 2>/dev/null
 fi
 printf '{"type":"result","subtype":"error_during_execution","is_error":true%s,"session_id":"cursor"}\n' "$INTERRUPT_ORIGIN"
}
tee -a "$D/events" | {
 while IFS= read -r line; do
  case "$line" in
  *'"control_request"'*) answer_interrupt "$line" ;;
  *'"type":"user"'*)
   case "$line" in
   *zz-notified-hang*) notification; start_turn; partial ;;
   *zz-notified*) notification "$NOTE"; start_turn; done_turn ;;
   *zz-hang*) start_turn; [ -z "$QUIET" ] && partial ;;
   *zz-tool*) start_turn; start_tool ;;
   *zz-leaves-bg*) start_turn; printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"id":"b1"}]}\n'; done_turn
    [ -n "$BG_ENDS" ] && { printf '{"type":"system","subtype":"background_tasks_changed","tasks":[]}\n'; ev bg_ended; } ;;
   *zz-finished-bg*) start_turn; printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"id":"b1"}]}\n'; start_tool; done_turn ;;
   *zz-bg*) start_turn; printf '{"type":"system","subtype":"background_tasks_changed","tasks":[{"id":"b1"}]}\n'; partial ;;
   *) start_turn; done_turn; [ -n "$AUTO" ] && autonomous ;;
   esac ;;
  esac
 done
}
`

const interruptSpawnScript = `#!/bin/sh
echo "$$" >> "$DIR/pids"
printf '{"type":"system","subtype":"init","session_id":"cursor"}\n'
perl -e 'setpgrp(0,0); open(my $f, ">", shift); print $f $$; close $f; exec @ARGV' "$DIR/tool_pid.tmp" sh -c "$TOOL_CMD" </dev/null >/dev/null 2>&1 &
while [ ! -s "$DIR/tool_pid.tmp" ]; do sleep 0.01; done
mv "$DIR/tool_pid.tmp" "$DIR/tool_pid"
sleep 30
`

type turnResult struct {
	resp     *llm.ChatResponse
	err      error
	sessions []llm.StreamEvent
}

func interruptFixture(t *testing.T, env ...string) (Options, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	if err := os.WriteFile(path, []byte(interruptCLIScript), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{Executable: path, WorkDir: dir, Identity: "identity", Persistent: true, PersistentIdleTimeout: time.Minute,
		PersistentStopTimeout: 5 * time.Second,
		Environment:           append(append(os.Environ(), "DIR="+dir, "SIDE="+filepath.Join(dir, "side")), env...)}
	t.Cleanup(func() {
		closePersistentSession(opts, dir)
		assertNoFakeCLIGroups(t, dir)
	})
	return opts, dir
}

func interruptChatRequest(session, text, cursor string) *llm.ChatRequest {
	return &llm.ChatRequest{SessionID: session, ProviderSessionCursor: cursor, Messages: []llm.Message{{Role: "user", Content: text}}}
}

func chatInterruptible(ctx context.Context, opts Options, dir, text, cursor string, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
	return NewClientWithOptions("sonnet", opts).ChatStream(ctx, interruptChatRequest(dir, text, cursor), onEvent)
}

func startInterruptibleTurn(ctx context.Context, opts Options, dir, text, cursor string) <-chan turnResult {
	out := make(chan turnResult, 1)
	go func() {
		var sessions []llm.StreamEvent
		resp, err := chatInterruptible(ctx, opts, dir, text, cursor, func(ev llm.StreamEvent) error {
			if ev.Type == llm.StreamEventProviderSession {
				sessions = append(sessions, ev)
			}
			return nil
		})
		out <- turnResult{resp: resp, err: err, sessions: sessions}
	}()
	return out
}

func awaitTurn(t *testing.T, out <-chan turnResult) turnResult {
	t.Helper()
	select {
	case res := <-out:
		return res
	case <-time.After(20 * time.Second):
		t.Fatal("turn did not return")
		return turnResult{}
	}
}

func warmInterruptFixture(t *testing.T, opts Options, dir string) string {
	t.Helper()
	resp, err := chatInterruptible(t.Context(), opts, dir, "zz-done", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProviderSessionCursor != interruptCursor {
		t.Fatalf("warm-up cursor = %q", resp.ProviderSessionCursor)
	}
	return resp.ProviderSessionCursor
}

func readCLIEvents(dir string) []string {
	data, _ := os.ReadFile(filepath.Join(dir, "events"))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func cliEventRecorded(dir, substring string) bool {
	for _, line := range readCLIEvents(dir) {
		if strings.Contains(line, substring) {
			return true
		}
	}
	return false
}

func waitForCLIEvent(t *testing.T, dir, substring string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cliEventRecorded(dir, substring) {
		if time.Now().After(deadline) {
			t.Fatalf("fake CLI never recorded %q; events: %v", substring, readCLIEvents(dir))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitForToolPID(t *testing.T, dir string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, err := os.ReadFile(filepath.Join(dir, "tool_pid")); err == nil && strings.TrimSpace(string(data)) != "" {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatal("tool process never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func requireProviderSession(t *testing.T, sessions []llm.StreamEvent) llm.StreamEvent {
	t.Helper()
	if len(sessions) != 1 {
		t.Fatalf("provider session events = %+v, want exactly one", sessions)
	}
	return sessions[0]
}

func processGroupAlive(t *testing.T, pgid int) bool {
	t.Helper()
	out, err := exec.Command("ps", "-axo", "pgid=,stat=").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == strconv.Itoa(pgid) && !strings.HasPrefix(fields[1], "Z") {
			return true
		}
	}
	return false
}

func waitForProcessGroupExit(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for processGroupAlive(t, pgid) {
		if time.Now().After(deadline) {
			t.Fatalf("tool process group %d survived the stop", pgid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertNoFakeCLIGroups(t *testing.T, dir string) {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(dir, "pids"))
	for _, field := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		if processGroupAlive(t, pid) {
			t.Errorf("fake CLI process group %d survived the test", pid)
		}
	}
}

func countCLIEvents(dir, substring string) int {
	count := 0
	for _, line := range readCLIEvents(dir) {
		if strings.Contains(line, substring) {
			count++
		}
	}
	return count
}

func TestInterruptKeepsProcessAndNextTurnGetsOwnAnswer(t *testing.T) {
	opts, dir := interruptFixture(t)
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("stopped turn err = %v", res.err)
	}
	if revoked.Load() != 0 {
		t.Fatal("confirmed interrupt revoked the bridge")
	}
	session := requireProviderSession(t, res.sessions)
	if !session.ProviderSessionCaughtUp || session.ProviderSessionCursor != cursor {
		t.Fatalf("provider session = %+v", session)
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", session.ProviderSessionCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != true {
		t.Fatalf("next turn content=%q timing=%v", next.Content, next.TimingMetadata)
	}
}

func TestInterruptWaitsForTurnStartBeforeWriting(t *testing.T) {
	opts, dir := interruptFixture(t)
	cursor := warmInterruptFixture(t, opts, dir)
	if err := os.WriteFile(filepath.Join(dir, "gate_init"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	time.Sleep(200 * time.Millisecond)
	if cliEventRecorded(dir, "control_request") {
		t.Fatal("interrupt was written before the turn started")
	}
	if err := os.WriteFile(filepath.Join(dir, "release_init"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("stopped turn err = %v", res.err)
	}
	events := readCLIEvents(dir)
	initAt, interruptAt := -1, -1
	for i, line := range events {
		if line == "init" {
			initAt = i
		}
		if strings.Contains(line, "control_request") {
			interruptAt = i
		}
	}
	if initAt < 0 || interruptAt < initAt {
		t.Fatalf("interrupt must follow the turn's init: %v", events)
	}
	if session := requireProviderSession(t, res.sessions); !session.ProviderSessionCaughtUp {
		t.Fatalf("provider session = %+v", session)
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", interruptCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.TimingMetadata["llm_process_reused"] != true {
		t.Fatalf("process was not kept: %v", next.TimingMetadata)
	}
}

func TestInterruptLateResultThenControlResponseKeepsProcess(t *testing.T) {
	opts, dir := interruptFixture(t, "LATE=1")
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) || revoked.Load() != 0 {
		t.Fatalf("err=%v revoked=%d", res.err, revoked.Load())
	}
	if session := requireProviderSession(t, res.sessions); !session.ProviderSessionCaughtUp {
		t.Fatalf("late result must still confirm the stop: %+v", session)
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", interruptCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != true {
		t.Fatalf("next turn content=%q timing=%v", next.Content, next.TimingMetadata)
	}
}

func TestInterruptWithoutAckKillsAfterTimeoutAndDoesNotReplay(t *testing.T) {
	opts, dir := interruptFixture(t, "SILENT=1")
	opts.PersistentStopTimeout = 300 * time.Millisecond
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	began := time.Now()
	cancel()
	res := awaitTurn(t, out)
	if elapsed := time.Since(began); elapsed > 3*time.Second {
		t.Fatalf("stop took %v with a 300ms timeout", elapsed)
	}
	if !errors.Is(res.err, context.Canceled) || revoked.Load() != 1 {
		t.Fatalf("err=%v revoked=%d", res.err, revoked.Load())
	}
	session := requireProviderSession(t, res.sessions)
	if session.ProviderSessionCaughtUp || session.ProviderSessionCursor != interruptCursor {
		t.Fatalf("killed turn with output must hand over an unconfirmed cursor: %+v", session)
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", session.ProviderSessionCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != false {
		t.Fatalf("next turn content=%q timing=%v", next.Content, next.TimingMetadata)
	}
	if n := countCLIEvents(dir, "zz-hang"); n != 1 {
		t.Fatalf("stopped message was replayed %d times", n)
	}
}

func TestInterruptErrorAcknowledgementKillsProcess(t *testing.T) {
	opts, dir := interruptFixture(t, "BAD_ACK=1")
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) || revoked.Load() != 1 {
		t.Fatalf("err=%v revoked=%d", res.err, revoked.Load())
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", interruptCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.TimingMetadata["llm_process_reused"] != false {
		t.Fatalf("error acknowledgement kept the process: %v", next.TimingMetadata)
	}
}

func TestInterruptMessageDuringDrainIsAnsweredByStoppedProcess(t *testing.T) {
	opts, dir := interruptFixture(t, "DRAIN_GATE=1")
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	waitForCLIEvent(t, dir, "control_request")
	next := startInterruptibleTurn(t.Context(), opts, dir, "zz-done", cursor)
	time.Sleep(100 * time.Millisecond)
	select {
	case early := <-next:
		t.Fatalf("message was answered before the stop completed: %+v", early)
	default:
	}
	if err := os.WriteFile(filepath.Join(dir, "release_ack"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if res := awaitTurn(t, out); !errors.Is(res.err, context.Canceled) {
		t.Fatalf("stopped turn err = %v", res.err)
	}
	nextRes := awaitTurn(t, next)
	if nextRes.err != nil {
		t.Fatalf("message sent during the stop failed: %v", nextRes.err)
	}
	if nextRes.resp.Content != "done" || nextRes.resp.TimingMetadata["llm_process_reused"] != true {
		t.Fatalf("content=%q timing=%v", nextRes.resp.Content, nextRes.resp.TimingMetadata)
	}
}

func TestInterruptOverlappingMessageOnLiveTurnIsRejected(t *testing.T) {
	opts, dir := interruptFixture(t)
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	_, err := chatInterruptible(t.Context(), opts, dir, "zz-done", cursor, nil)
	if err == nil || !llm.IsUnsafeForRetry(err) || !strings.Contains(err.Error(), "already has an active turn") {
		t.Fatalf("overlapping message err = %v", err)
	}
	cancel()
	if res := awaitTurn(t, out); !errors.Is(res.err, context.Canceled) {
		t.Fatalf("live turn err = %v", res.err)
	}
}

func TestInterruptStaleAutonomousTurnIsNotReturnedToNextMessage(t *testing.T) {
	opts, dir := interruptFixture(t, "AUTO=1")
	cursor := warmInterruptFixture(t, opts, dir)
	waitForCLIEvent(t, dir, "autonomous_done")
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", cursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != false {
		t.Fatalf("content=%q timing=%v", next.Content, next.TimingMetadata)
	}
}

func TestNotificationTurnResultIsNotTheAnswer(t *testing.T) {
	for name, note := range map[string]string{"empty": "", "with text": "The job finished."} {
		t.Run(name, func(t *testing.T) {
			opts, dir := interruptFixture(t, "NOTE="+note)
			resp, err := chatInterruptible(t.Context(), opts, dir, "zz-notified", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(resp.Content, note) || !strings.HasSuffix(resp.Content, "done") {
				t.Fatalf("content = %q", resp.Content)
			}
			next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", resp.ProviderSessionCursor, nil)
			if err != nil {
				t.Fatal(err)
			}
			if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != true {
				t.Fatalf("next turn content=%q timing=%v", next.Content, next.TimingMetadata)
			}
		})
	}
}

func TestStopAfterNotificationTurnWaitsForTheRealTurn(t *testing.T) {
	opts, dir := interruptFixture(t)
	cursor := warmInterruptFixture(t, opts, dir)
	if err := os.WriteFile(filepath.Join(dir, "gate_init"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-notified-hang", cursor)
	waitForCLIEvent(t, dir, "notified")
	time.Sleep(100 * time.Millisecond)
	cancel()
	time.Sleep(200 * time.Millisecond)
	if cliEventRecorded(dir, "control_request") {
		t.Fatal("interrupt was written before the real turn started")
	}
	if err := os.WriteFile(filepath.Join(dir, "release_init"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("stopped turn err = %v", res.err)
	}
	if session := requireProviderSession(t, res.sessions); !session.ProviderSessionCaughtUp {
		t.Fatalf("provider session = %+v", session)
	}
	if err := os.Remove(filepath.Join(dir, "gate_init")); err != nil {
		t.Fatal(err)
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", cursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != true {
		t.Fatalf("next turn content=%q timing=%v", next.Content, next.TimingMetadata)
	}
}

func TestInterruptThatHitsNotificationTurnKillsProcess(t *testing.T) {
	opts, dir := interruptFixture(t, `INTERRUPT_ORIGIN=,"origin":{"kind":"task-notification"}`)
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) || revoked.Load() != 1 {
		t.Fatalf("err=%v revoked=%d", res.err, revoked.Load())
	}
	for _, session := range res.sessions {
		if session.ProviderSessionCaughtUp {
			t.Fatal("the interrupted notification turn confirmed the queued message")
		}
	}
}

func TestSpawnStopDoesNotConfirmNotificationTurn(t *testing.T) {
	t.Setenv("AAGENT_CLAUDE_CLI_PERSISTENT", "0")
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	script := "#!/bin/sh\n" +
		`printf '{"type":"system","subtype":"init","session_id":"cursor"}\n{"type":"result","subtype":"success","result":"","origin":{"kind":"task-notification"},"session_id":"cursor"}\n{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}}\n'` +
		"\nsleep 30\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var sessions []llm.StreamEvent
	_, err := chatInterruptible(ctx, Options{Executable: path, WorkDir: dir, Identity: "identity"}, dir, "question", "", func(ev llm.StreamEvent) error {
		if ev.Type == llm.StreamEventContentDelta {
			cancel()
		}
		if ev.Type == llm.StreamEventProviderSession {
			sessions = append(sessions, ev)
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if session := requireProviderSession(t, sessions); session.ProviderSessionCaughtUp {
		t.Fatal("a notification turn confirmed the stopped message")
	}
}

func TestInterruptStopEndsToolProcessGroups(t *testing.T) {
	for name, tc := range map[string]struct {
		env     []string
		timeout time.Duration
		keeps   bool
	}{
		"TERM-trapping tool is killed at the stop deadline": {[]string{"TERM_TOOL=1", `TOOL_CMD=trap "" TERM; sleep 1; touch "$SIDE"`}, 500 * time.Millisecond, true},
		"unanswered interrupt kills the tool group":         {[]string{"SILENT=1", `TOOL_CMD=sleep 1; touch "$SIDE"`}, 300 * time.Millisecond, false},
		"TERM stops the tool group":                         {[]string{"TERM_TOOL=1", `TOOL_CMD=sleep 1; touch "$SIDE"`}, 5 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			opts, dir := interruptFixture(t, tc.env...)
			opts.PersistentStopTimeout = tc.timeout
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := startInterruptibleTurn(ctx, opts, dir, "zz-tool", "")
			toolPID := waitForToolPID(t, dir)
			toolStarted := time.Now()
			cancel()
			res := awaitTurn(t, out)
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("stopped turn err = %v", res.err)
			}
			waitForProcessGroupExit(t, toolPID)
			time.Sleep(time.Until(toolStarted.Add(1500 * time.Millisecond)))
			if _, err := os.Stat(filepath.Join(dir, "side")); err == nil {
				t.Fatal("tool finished its side effect after the stop")
			}
			session := requireProviderSession(t, res.sessions)
			next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", session.ProviderSessionCursor, nil)
			if err != nil {
				t.Fatal(err)
			}
			if reused := next.TimingMetadata["llm_process_reused"] == true; reused != tc.keeps {
				t.Fatalf("process reused=%v, want %v: %v", reused, tc.keeps, next.TimingMetadata)
			}
		})
	}
}

func TestInterruptSpawnTransportKillsToolProcessGroup(t *testing.T) {
	t.Setenv("AAGENT_CLAUDE_CLI_PERSISTENT", "0")
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	if err := os.WriteFile(path, []byte(interruptSpawnScript), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{Executable: path, WorkDir: dir, Identity: "identity",
		Environment: append(os.Environ(), "DIR="+dir, "SIDE="+filepath.Join(dir, "side"), `TOOL_CMD=sleep 1; touch "$SIDE"`)}
	t.Cleanup(func() { assertNoFakeCLIGroups(t, dir) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-tool", "")
	toolPID := waitForToolPID(t, dir)
	toolStarted := time.Now()
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("spawn stop err = %v", res.err)
	}
	if processGroupAlive(t, toolPID) {
		t.Fatal("spawn cancellation left the tool process group alive")
	}
	time.Sleep(time.Until(toolStarted.Add(1500 * time.Millisecond)))
	if _, err := os.Stat(filepath.Join(dir, "side")); err == nil {
		t.Fatal("tool finished its side effect after spawn cancellation")
	}
}

func TestInterruptWithBackgroundTaskKillsProcess(t *testing.T) {
	opts, dir := interruptFixture(t)
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-bg", cursor)
	waitForCLIEvent(t, dir, "zz-bg")
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) || revoked.Load() != 1 {
		t.Fatalf("err=%v revoked=%d", res.err, revoked.Load())
	}
	if session := requireProviderSession(t, res.sessions); !session.ProviderSessionCaughtUp {
		t.Fatalf("background kill after a confirmed interrupt must stay caught up: %+v", session)
	}
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", interruptCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.TimingMetadata["llm_process_reused"] != false {
		t.Fatalf("background task kept the process: %v", next.TimingMetadata)
	}
}

func TestStopAfterCompletedTurnWithBackgroundTaskKillsProcess(t *testing.T) {
	opts, dir := interruptFixture(t, "TOOL_CMD=sleep 30")
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := chatInterruptible(ctx, opts, dir, "zz-finished-bg", "", func(ev llm.StreamEvent) error {
		if ev.Type == llm.StreamEventUsage {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || revoked.Load() != 1 {
		t.Fatalf("err=%v revoked=%d", err, revoked.Load())
	}
	if processGroupAlive(t, waitForToolPID(t, dir)) {
		t.Fatal("background task survived the stop")
	}
}

func TestStopWithEarlierBackgroundTaskDoesNotConfirmDelivery(t *testing.T) {
	opts, dir := interruptFixture(t)
	var revoked atomic.Int32
	opts.MCPBridge = func(context.Context, string) (string, func(), error) { return `{}`, func() { revoked.Add(1) }, nil }
	if _, err := chatInterruptible(t.Context(), opts, dir, "zz-leaves-bg", "", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", interruptCursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	res := awaitTurn(t, out)
	if !errors.Is(res.err, context.Canceled) || revoked.Load() != 1 {
		t.Fatalf("err=%v revoked=%d", res.err, revoked.Load())
	}
	for _, session := range res.sessions {
		if session.ProviderSessionCaughtUp {
			t.Fatal("a result that may belong to an autonomous turn confirmed the message")
		}
	}
}

func TestBackgroundTaskEndingWhileIdleReplacesProcess(t *testing.T) {
	opts, dir := interruptFixture(t, "BG_ENDS=1")
	if _, err := chatInterruptible(t.Context(), opts, dir, "zz-leaves-bg", "", nil); err != nil {
		t.Fatal(err)
	}
	waitForCLIEvent(t, dir, "bg_ended")
	time.Sleep(100 * time.Millisecond)
	next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", interruptCursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Content != "done" || next.TimingMetadata["llm_process_reused"] != false {
		t.Fatalf("next turn content=%q timing=%v", next.Content, next.TimingMetadata)
	}
}

func TestStopKillsToolWhenCLIDiesDuringInterrupt(t *testing.T) {
	opts, dir := interruptFixture(t, "DIE_ON_INTERRUPT=1", "TOOL_CMD=sleep 30")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-tool", "")
	pid := waitForToolPID(t, dir)
	cancel()
	if res := awaitTurn(t, out); !errors.Is(res.err, context.Canceled) {
		t.Fatalf("err = %v", res.err)
	}
	if processGroupAlive(t, pid) {
		t.Fatal("tool survived the CLI that died during the stop")
	}
}

func TestStopDuringKillRecoveryReportsProviderSession(t *testing.T) {
	opts, dir := killedCLIFixture(t, true, "1", "exit143")
	opts.PersistentStopTimeout = 200 * time.Millisecond
	t.Cleanup(func() { closePersistentSession(NewClientWithOptions("sonnet", opts).options, dir) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resumed := false
	var sessions []llm.StreamEvent
	_, err := NewClientWithOptions("sonnet", opts).ChatStream(ctx, interruptChatRequest(dir, "original-request", ""), func(ev llm.StreamEvent) error {
		resumed = resumed || ev.RuntimeStatus == "cli_killed"
		if resumed && ev.Type == llm.StreamEventContentDelta && strings.Contains(ev.ContentDelta, "second") {
			cancel()
		}
		if ev.Type == llm.StreamEventProviderSession {
			sessions = append(sessions, ev)
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if session := requireProviderSession(t, sessions); session.ProviderSessionCursor != interruptCursor {
		t.Fatalf("provider session = %+v", session)
	}
}

func TestInterruptGateCallsAreCancelledOrKillTheProcess(t *testing.T) {
	for name, tc := range map[string]struct {
		neverReturns bool
		keeps        bool
		timeout      time.Duration
	}{
		"blocked gate call is cancelled and the process is kept": {false, true, 5 * time.Second},
		"gate call that never returns kills the process":         {true, false, 500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			opts, dir := interruptFixture(t)
			opts.PersistentStopTimeout = tc.timeout
			var gate *llm.MCPTurnGate
			var revoked atomic.Int32
			opts.MCPBridge = func(ctx context.Context, _ string) (string, func(), error) {
				gate = llm.MCPTurnGateFrom(ctx)
				return `{}`, func() { revoked.Add(1) }, nil
			}
			cursor := warmInterruptFixture(t, opts, dir)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
			waitForCLIEvent(t, dir, "zz-hang")
			callCtx, leave, err := gate.Enter(context.WithoutCancel(t.Context()))
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				<-callCtx.Done()
				if tc.neverReturns {
					<-release
				}
				leave()
			}()
			cancel()
			res := awaitTurn(t, out)
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("stopped turn err = %v", res.err)
			}
			if tc.keeps {
				if revoked.Load() != 0 {
					t.Fatal("cancelled gate call revoked the bridge")
				}
			} else if revoked.Load() != 1 {
				t.Fatalf("revoked=%d, want the process killed", revoked.Load())
			}
			next, err := chatInterruptible(t.Context(), opts, dir, "zz-done", interruptCursor, nil)
			if err != nil {
				t.Fatal(err)
			}
			if reused := next.TimingMetadata["llm_process_reused"] == true; reused != tc.keeps {
				t.Fatalf("process reused=%v, want %v", reused, tc.keeps)
			}
		})
	}
}

func TestInterruptShutdownDuringStopReturnsPromptly(t *testing.T) {
	opts, dir := interruptFixture(t, "SILENT=1")
	opts.PersistentStopTimeout = 10 * time.Second
	cursor := warmInterruptFixture(t, opts, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
	waitForCLIEvent(t, dir, "zz-hang")
	cancel()
	waitForCLIEvent(t, dir, "control_request")
	began := time.Now()
	ClosePersistentProcesses()
	res := awaitTurn(t, out)
	if elapsed := time.Since(began); elapsed > 3*time.Second {
		t.Fatalf("shutdown waited %v for the stop", elapsed)
	}
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("stopped turn err = %v", res.err)
	}
}

func TestTurnTimingReportsStopOutcome(t *testing.T) {
	killed := newTurnTiming("cli_persistent", false)
	killed.recordStop("killed", "timeout", 250*time.Millisecond)
	if m := killed.metadata(); m["llm_stop"] != "killed" || m["llm_stop_reason"] != "timeout" || m["llm_stop_ms"] != int64(250) {
		t.Fatalf("killed stop metadata = %v", m)
	}
	interrupted := newTurnTiming("cli_persistent", true)
	interrupted.recordStop("interrupted", "ignored", 12*time.Millisecond)
	if m := interrupted.metadata(); m["llm_stop"] != "interrupted" || m["llm_stop_ms"] != int64(12) {
		t.Fatalf("interrupted stop metadata = %v", m)
	} else if _, ok := m["llm_stop_reason"]; ok {
		t.Fatalf("stop reason must only be reported for kills: %v", m)
	}
}

func TestInterruptProviderSessionEventDescribesStoppedTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		env       []string
		timeout   time.Duration
		wantEvent bool
		caughtUp  bool
	}{
		"confirmed":             {nil, 5 * time.Second, true, true},
		"killed with output":    {[]string{"SILENT=1"}, 300 * time.Millisecond, true, false},
		"killed without output": {[]string{"SILENT=1", "QUIET=1"}, 300 * time.Millisecond, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			opts, dir := interruptFixture(t, tc.env...)
			opts.PersistentStopTimeout = tc.timeout
			cursor := warmInterruptFixture(t, opts, dir)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := startInterruptibleTurn(ctx, opts, dir, "zz-hang", cursor)
			waitForCLIEvent(t, dir, "zz-hang")
			cancel()
			res := awaitTurn(t, out)
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("stopped turn err = %v", res.err)
			}
			if !tc.wantEvent {
				if len(res.sessions) != 0 {
					t.Fatalf("unexpected provider session events: %+v", res.sessions)
				}
				return
			}
			session := requireProviderSession(t, res.sessions)
			if session.ProviderSessionCaughtUp != tc.caughtUp || session.ProviderSessionCursor != interruptCursor {
				t.Fatalf("provider session = %+v, want caughtUp=%v", session, tc.caughtUp)
			}
		})
	}
}
