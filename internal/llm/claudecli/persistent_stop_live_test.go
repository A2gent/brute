package claudecli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

const liveStopToolSeconds = 8

var liveStopScenarios = []string{"text", "bash", "trap", "background", "mcp"}

type liveStopResult struct {
	Scenario, Mode        string
	StopMS, NextTTFTMS    float64
	NextReused            bool
	Recalled              bool
	ToolFinishedAfterStop bool
	MCPCallEnded          bool
	Err                   string
}

func TestLivePersistentStop(t *testing.T) {
	if os.Getenv("AAGENT_CLAUDE_STOP_LIVE") != "1" {
		t.Skip("set AAGENT_CLAUDE_STOP_LIVE=1 to stop real CLI turns")
	}
	t.Setenv("AAGENT_CLAUDE_CLI_PERSISTENT", "false")
	model := firstNonEmpty(os.Getenv("AAGENT_CLAUDE_STOP_MODEL"), "haiku")
	trials, _ := strconv.Atoi(os.Getenv("AAGENT_CLAUDE_STOP_TRIALS"))
	if trials <= 0 {
		trials = 5
	}
	t.Cleanup(ClosePersistentProcesses)
	mcp := newBenchMCP(t)
	ended := collectLiveMCPWaits(t, mcp)

	var mu sync.Mutex
	var results []liveStopResult
	var running sync.WaitGroup
	slots := make(chan struct{}, 4)
	for trial := range trials {
		for _, scenario := range liveStopScenarios {
			for _, mode := range []string{"kill", "interrupt"} {
				workDir := liveStopWorkDir(t)
				running.Go(func() {
					slots <- struct{}{}
					defer func() { <-slots }()
					result := liveStopTrial(t.Context(), mcp, ended, workDir, model, scenario, mode, trial)
					mu.Lock()
					results = append(results, result)
					mu.Unlock()
				})
			}
		}
	}
	running.Wait()

	for _, scenario := range liveStopScenarios {
		for _, mode := range []string{"kill", "interrupt"} {
			var stops, ttfts []float64
			var reused, recalled, survived, callsEnded, n int
			for _, r := range results {
				if r.Scenario != scenario || r.Mode != mode {
					continue
				}
				if r.Err != "" {
					t.Errorf("%s/%s: %s", scenario, mode, r.Err)
					continue
				}
				n++
				stops, ttfts = append(stops, r.StopMS), append(ttfts, r.NextTTFTMS)
				reused += boolCount(r.NextReused)
				recalled += boolCount(r.Recalled)
				survived += boolCount(r.ToolFinishedAfterStop)
				callsEnded += boolCount(r.MCPCallEnded)
			}
			t.Logf("%-10s %-9s n=%d stop_ms p50=%.0f max=%.0f next_ttft_ms p50=%.0f max=%.0f reused=%d recalled=%d tool_finished_after_stop=%d mcp_call_ended=%d",
				scenario, mode, n, percentile(stops, .5), percentile(stops, 1), percentile(ttfts, .5), percentile(ttfts, 1), reused, recalled, survived, callsEnded)
			if survived > 0 || recalled != n || (mode == "interrupt" && scenario != "background" && reused != n) || (scenario == "background" && reused > 0) || (scenario == "mcp" && callsEnded != n) {
				t.Errorf("%s/%s did not stop cleanly", scenario, mode)
			}
		}
	}
	writeBenchOut(t, results)
}

func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func liveStopWorkDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(home, ".claude", "projects", regexp.MustCompile(`[^a-zA-Z0-9]`).ReplaceAllString(dir, "-"))
	t.Cleanup(func() {
		if strings.Contains(projectDir, "TestLivePersistentStop") {
			_ = os.RemoveAll(projectDir)
		}
	})
	return dir
}

func collectLiveMCPWaits(t *testing.T, mcp *benchMCP) func(string) bool {
	var mu sync.Mutex
	seen := map[string]bool{}
	go func() {
		for {
			select {
			case <-t.Context().Done():
				return
			case <-mcp.waitStarted:
			case marker := <-mcp.waitEnded:
				mu.Lock()
				seen[marker] = true
				mu.Unlock()
			}
		}
	}()
	return func(marker string) bool {
		mu.Lock()
		defer mu.Unlock()
		return seen[marker]
	}
}

func liveStopTrial(parent context.Context, mcp *benchMCP, callEnded func(string) bool, workDir, model, scenario, mode string, trial int) liveStopResult {
	result := liveStopResult{Scenario: scenario, Mode: mode}
	id := fmt.Sprintf("stop-%s-%s-%d-%s", scenario, mode, trial, newUUID()[:8])
	codeword := "codeword-" + newUUID()[:6]
	opts := Options{WorkDir: workDir, Identity: "stop", Persistent: true, PersistentMaxProcesses: 64,
		MCPBridge: mcp.hook, MCPBridgeGeneration: "stop"}
	if mode == "kill" {
		opts.PersistentStopTimeout = -1
	}
	client := NewClientWithOptions(model, opts)
	defer closePersistentSession(client.options, id)
	req := &llm.ChatRequest{SessionID: id, SystemPrompt: "This is an automated test. Do exactly what the latest user message says.",
		Tools: []llm.ToolDefinition{{Name: "bash"}}}
	parent, cancelTrial := context.WithTimeout(context.WithValue(parent, "session_id", id), 2*time.Minute)
	defer cancelTrial()

	ask := func(ctx context.Context, prompt string, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
		req.Messages = []llm.Message{{Role: "user", Content: prompt}}
		resp, err := client.ChatStream(ctx, req, onEvent)
		if resp != nil {
			req.ProviderSessionCursor = resp.ProviderSessionCursor
		}
		return resp, err
	}
	if _, err := ask(parent, "Reply with exactly OK. Do not use tools.", nil); err != nil {
		result.Err = "first turn: " + err.Error()
		return result
	}

	started, finished := filepath.Join(workDir, "started"), filepath.Join(workDir, "finished")
	prompt := map[string]string{
		"text":       "Do not use tools. Write a 700 word story about a lighthouse.",
		"bash":       fmt.Sprintf("Run exactly this command once with the Bash tool in the foreground: touch %s && sleep %d && touch %s", started, liveStopToolSeconds, finished),
		"trap":       fmt.Sprintf("Run exactly this command once with the Bash tool in the foreground: sh -c 'trap \"\" TERM INT HUP; touch %s; sleep %d; touch %s'", started, liveStopToolSeconds, finished),
		"background": fmt.Sprintf("First use the Bash tool with run_in_background=true to run: sleep %d && touch %s\nThen, in a second Bash call in the foreground, run: touch %s && sleep 30", liveStopToolSeconds, finished, started),
		"mcp":        fmt.Sprintf("Call the mcp__a2gent__bench_wait tool exactly once with marker %q.", id),
	}[scenario]
	stopCtx, stop := context.WithCancel(parent)
	defer stop()
	stoppedAt := make(chan time.Time, 1)
	textSeen := make(chan struct{})
	var once sync.Once
	go func() {
		active := func() bool {
			switch scenario {
			case "bash", "trap", "background":
				_, err := os.Stat(started)
				return err == nil
			case "mcp":
				return mcp.count(id) > 0
			}
			select {
			case <-textSeen:
				return true
			default:
				return false
			}
		}
		for !active() && stopCtx.Err() == nil {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
		stoppedAt <- time.Now()
		stop()
	}()
	_, err := ask(stopCtx, "Codeword: "+codeword+". "+prompt, func(ev llm.StreamEvent) error {
		if ev.Type == llm.StreamEventContentDelta {
			once.Do(func() { close(textSeen) })
		}
		if ev.Type == llm.StreamEventProviderSession {
			req.ProviderSessionCursor = ev.ProviderSessionCursor
		}
		return nil
	})
	returned := time.Now()
	if !errors.Is(err, context.Canceled) {
		result.Err = fmt.Sprintf("stopped turn returned %v", err)
		return result
	}
	cancelledAt := <-stoppedAt
	result.StopMS = float64(returned.Sub(cancelledAt).Microseconds()) / 1000

	resp, err := ask(parent, "Do not use tools. Reply with only the codeword from my previous message.", nil)
	if err != nil {
		result.Err = "next turn: " + err.Error()
		return result
	}
	result.NextReused = resp.TimingMetadata["llm_process_reused"] == true
	result.NextTTFTMS, _ = metric(benchTurn{Timing: resp.TimingMetadata}, "llm_ttft_ms")
	result.Recalled = strings.Contains(resp.Content, codeword)
	result.MCPCallEnded = callEnded(id)
	if scenario == "bash" || scenario == "trap" || scenario == "background" {
		time.Sleep(time.Until(cancelledAt.Add((liveStopToolSeconds + 1) * time.Second)))
		_, statErr := os.Stat(finished)
		result.ToolFinishedAfterStop = statErr == nil
	}
	return result
}
