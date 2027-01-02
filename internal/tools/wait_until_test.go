package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runWaitUntil(t *testing.T, ctx context.Context, dir string, params map[string]interface{}) *Result {
	t.Helper()
	raw, _ := json.Marshal(params)
	result, err := NewWaitUntilTool(dir).Execute(ctx, raw)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return result
}

func TestWaitUntilMetOnSecondAttempt(t *testing.T) {
	dir := t.TempDir()
	result := runWaitUntil(t, context.Background(), dir, map[string]interface{}{
		"command":          "if [ -f marker ]; then echo ready; exit 0; fi; touch marker; exit 1",
		"interval_seconds": 1,
		"timeout_seconds":  10,
	})
	if !result.Success || result.Metadata["attempts"] != 2 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Output, "condition met after 2 attempt(s)") || !strings.Contains(result.Output, "ready") {
		t.Fatalf("output = %q", result.Output)
	}
}

func TestWaitUntilNotMetYetIsNotAnError(t *testing.T) {
	start := time.Now()
	result := runWaitUntil(t, context.Background(), t.TempDir(), map[string]interface{}{
		"command":          "echo not yet; exit 1",
		"interval_seconds": 1,
		"timeout_seconds":  1,
	})
	if !result.Success || result.Error != "" || result.Metadata["status"] != waitUntilNotMetStatus {
		t.Fatalf("result = %+v", result)
	}
	if !strings.HasPrefix(result.Output, "condition not met yet after") || !strings.Contains(result.Output, "not yet") || !strings.Contains(result.Output, "call wait_until again with its real remaining duration (up to 1800)") {
		t.Fatalf("output = %q", result.Output)
	}
	if elapsed, _ := result.Metadata["elapsed_ms"].(int64); elapsed < 1000 {
		t.Fatalf("elapsed_ms = %v, want at least the 1s timeout", result.Metadata["elapsed_ms"])
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
}

func TestWaitUntilReturnsPendingBeforeCallDeadline(t *testing.T) {
	cases := map[string]func() (context.Context, context.CancelFunc){
		"caller deadline": func() (context.Context, context.CancelFunc) {
			return WithCallDeadline(context.Background(), time.Now().Add(4*time.Second)), func() {}
		},
		"context deadline": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 4*time.Second)
		},
	}
	for name, newCtx := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := newCtx()
			defer cancel()
			start := time.Now()
			result := runWaitUntil(t, ctx, t.TempDir(), map[string]interface{}{
				"command":          "echo not yet; exit 1",
				"interval_seconds": 1,
				"timeout_seconds":  600,
			})
			if elapsed := time.Since(start); elapsed >= 4*time.Second {
				t.Fatalf("wait returned after %v, past the 4s call deadline", elapsed)
			}
			if !result.Success || result.Metadata["status"] != waitUntilPendingStatus {
				t.Fatalf("result = %+v", result)
			}
			remaining, _ := result.Metadata["remaining_seconds"].(int)
			if remaining < 590 || remaining > 600 {
				t.Fatalf("remaining_seconds = %v, want just under 600", result.Metadata["remaining_seconds"])
			}
			if !strings.HasPrefix(result.Output, "still waiting after") || !strings.Contains(result.Output, "not yet") || !strings.Contains(result.Output, "timeout_seconds=") {
				t.Fatalf("output = %q", result.Output)
			}
		})
	}
}

func TestWaitUntilKeepsLastOutputWhenDeadlineInterruptsCheck(t *testing.T) {
	ctx := WithCallDeadline(context.Background(), time.Now().Add(5*time.Second))
	result := runWaitUntil(t, ctx, t.TempDir(), map[string]interface{}{
		"command":          "if [ -f marker ]; then sleep 30; fi; touch marker; echo step 1; exit 1",
		"interval_seconds": 1,
		"timeout_seconds":  600,
	})
	if !result.Success || result.Metadata["status"] != waitUntilPendingStatus || !strings.Contains(result.Output, "step 1") {
		t.Fatalf("result = %+v", result)
	}
}

func TestWaitUntilMetBeforeCallDeadline(t *testing.T) {
	ctx := WithCallDeadline(context.Background(), time.Now().Add(10*time.Second))
	result := runWaitUntil(t, ctx, t.TempDir(), map[string]interface{}{
		"command":          "if [ -f marker ]; then echo ready; exit 0; fi; touch marker; exit 1",
		"interval_seconds": 1,
		"timeout_seconds":  600,
	})
	if !result.Success || result.Metadata["status"] != nil || !strings.Contains(result.Output, "condition met") {
		t.Fatalf("result = %+v", result)
	}
}

func TestWaitUntilGuidanceAsksForRealTimeout(t *testing.T) {
	tool := NewWaitUntilTool(t.TempDir())
	for name, text := range map[string]string{"prompt hint": tool.PromptHint(), "description": tool.Description()} {
		for _, want := range []string{"timeout_seconds to the real expected duration", "alive_command", "fail_command", "pending"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s misses %q: %s", name, want, text)
			}
		}
	}
}

func TestCallDeadlineKeepsEarliest(t *testing.T) {
	early := time.Now().Add(time.Minute)
	ctx := WithCallDeadline(WithCallDeadline(context.Background(), early), early.Add(time.Hour))
	if got, ok := CallDeadline(ctx); !ok || !got.Equal(early) {
		t.Fatalf("deadline = %v %v, want %v", got, ok, early)
	}
	ctx, cancel := context.WithDeadline(ctx, early.Add(-30*time.Second))
	defer cancel()
	if got, _ := CallDeadline(ctx); !got.Equal(early.Add(-30 * time.Second)) {
		t.Fatalf("deadline = %v, want the earlier context deadline", got)
	}
}

func TestWaitUntilStopsEarly(t *testing.T) {
	cases := []struct {
		name, key, check, wantErr string
	}{
		{"fail command matches", "fail_command", "grep -q ERROR job.log", "fail_command matched"},
		{"job exited", "alive_command", "false", "awaited job exited before the condition was met"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			start := time.Now()
			result := runWaitUntil(t, context.Background(), dir, map[string]interface{}{
				"command":         "echo ERROR > job.log; grep -q DONE job.log",
				tc.key:            tc.check,
				"timeout_seconds": 60,
			})
			if result.Success || result.Error != tc.wantErr {
				t.Fatalf("result = %+v", result)
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("early stop took %v", elapsed)
			}
		})
	}
}

func TestWaitUntilAliveCommandRechecksCondition(t *testing.T) {
	result := runWaitUntil(t, context.Background(), t.TempDir(), map[string]interface{}{
		"command":         "test -f done",
		"alive_command":   "touch done; false",
		"timeout_seconds": 60,
	})
	if !result.Success {
		t.Fatalf("result = %+v", result)
	}
}

func TestWaitUntilCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	result := runWaitUntil(t, ctx, t.TempDir(), map[string]interface{}{
		"command":         "sleep 30",
		"timeout_seconds": 60,
	})
	if result.Success || result.Error != "wait canceled" {
		t.Fatalf("result = %+v", result)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancel took %v", elapsed)
	}
}

func writeWaitLog(t *testing.T, dir, content string, age time.Duration) {
	t.Helper()
	path := filepath.Join(dir, "job.log")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	modified := time.Now().Add(-age)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func numberedLines(count int) string {
	var lines strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&lines, "line-%02d\n", i)
	}
	return lines.String()
}

func TestWaitUntilReportsProgressWhenUnmet(t *testing.T) {
	cases := []struct {
		name         string
		command      string
		params       map[string]interface{}
		want, absent []string
	}{
		{"log tail", "grep -q DONE job.log", map[string]interface{}{"log_file": "job.log"},
			[]string{"log_file job.log (96 bytes, modified ", "line-03", "line-12"}, []string{"line-02"}},
		{"missing log", "false", map[string]interface{}{"log_file": "nope.log"},
			[]string{"log_file nope.log: missing"}, nil},
		{"status command", "false", map[string]interface{}{"status_command": "echo slots 3/14; exit 2"},
			[]string{"status_command (exit code 2):\nslots 3/14"}, nil},
		{"stderr only check", "echo noise >&2; false", map[string]interface{}{"status_command": "echo progress"},
			[]string{"noise", "progress"}, nil},
		{"check printed stdout", "echo step 4; false", map[string]interface{}{"log_file": "job.log", "status_command": "echo progress"},
			[]string{"step 4"}, []string{"progress", "log_file"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeWaitLog(t, dir, numberedLines(12), 0)
			params := map[string]interface{}{"command": tc.command, "interval_seconds": 1, "timeout_seconds": 1}
			for key, value := range tc.params {
				params[key] = value
			}
			result := runWaitUntil(t, context.Background(), dir, params)
			if !result.Success || result.Metadata["status"] != waitUntilNotMetStatus {
				t.Fatalf("result = %+v", result)
			}
			for _, want := range tc.want {
				if !strings.Contains(result.Output, want) {
					t.Errorf("output misses %q: %q", want, result.Output)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(result.Output, absent) {
					t.Errorf("output has unexpected %q: %q", absent, result.Output)
				}
			}
		})
	}
}

func TestWaitUntilPendingReportStaysWithinCallDeadline(t *testing.T) {
	cases := map[string]struct {
		status, want string
	}{
		"quick status":   {"echo queued behind 2 jobs", "queued behind 2 jobs"},
		"hanging status": {"echo partial; sleep 30", "partial"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deadline := time.Now().Add(9 * time.Second)
			result := runWaitUntil(t, WithCallDeadline(context.Background(), deadline), t.TempDir(), map[string]interface{}{
				"command":          "false",
				"status_command":   tc.status,
				"interval_seconds": 1,
				"timeout_seconds":  600,
			})
			if !time.Now().Before(deadline) {
				t.Fatal("report ran past the call deadline")
			}
			if !result.Success || result.Metadata["status"] != waitUntilPendingStatus || !strings.Contains(result.Output, tc.want) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestWaitUntilStalled(t *testing.T) {
	cases := map[string]struct {
		logAge time.Duration
		params map[string]interface{}
		want   string
	}{
		"log already old":         {time.Hour, map[string]interface{}{"log_file": "job.log", "stall_seconds": 600}, "line-12"},
		"status output unchanged": {0, map[string]interface{}{"status_command": "echo frame 7", "stall_seconds": 2}, "frame 7"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeWaitLog(t, dir, numberedLines(12), tc.logAge)
			params := map[string]interface{}{"command": "false", "interval_seconds": 1, "timeout_seconds": 60}
			for key, value := range tc.params {
				params[key] = value
			}
			start := time.Now()
			result := runWaitUntil(t, context.Background(), dir, params)
			if !result.Success || result.Metadata["status"] != waitUntilStalledStatus {
				t.Fatalf("result = %+v", result)
			}
			if !strings.Contains(result.Output, tc.want) || !strings.Contains(result.Output, "Status: stalled") {
				t.Fatalf("output = %q", result.Output)
			}
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Fatalf("stall took %v", elapsed)
			}
		})
	}
}

func TestWaitUntilProgressPreventsStall(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"log grows":             {"command": "echo tick >> job.log; false", "log_file": "job.log"},
		"status output changes": {"command": "echo tick >> job.log; false", "status_command": "wc -c < job.log"},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			params["stall_seconds"] = 3
			params["interval_seconds"] = 1
			params["timeout_seconds"] = 5
			result := runWaitUntil(t, context.Background(), t.TempDir(), params)
			if !result.Success || result.Metadata["status"] != waitUntilNotMetStatus {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestWaitUntilConditionWinsOverStall(t *testing.T) {
	dir := t.TempDir()
	writeWaitLog(t, dir, "DONE\n", time.Hour)
	result := runWaitUntil(t, context.Background(), dir, map[string]interface{}{
		"command": "grep -q DONE job.log", "log_file": "job.log", "stall_seconds": 1,
	})
	if !result.Success || result.Metadata["status"] != nil || !strings.Contains(result.Output, "condition met") {
		t.Fatalf("result = %+v", result)
	}
}

func TestWaitUntilAnyCommands(t *testing.T) {
	cases := map[string]struct {
		params map[string]interface{}
		want   string
	}{
		"does not block on slow check": {map[string]interface{}{"any_commands": []string{"sleep 50", "echo job b ready"}}, "echo job b ready"},
		"combines with command":        {map[string]interface{}{"command": "true", "any_commands": []string{"false"}}, "true"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			result := runWaitUntil(t, context.Background(), t.TempDir(), tc.params)
			if !result.Success || result.Metadata["matched_command"] != tc.want || !strings.Contains(result.Output, "Matched: "+tc.want) {
				t.Fatalf("result = %+v", result)
			}
			if elapsed := time.Since(start); elapsed > 20*time.Second {
				t.Fatalf("match took %v", elapsed)
			}
		})
	}
}

func TestWaitUntilAnyCommandsUnmetLabelsOutput(t *testing.T) {
	result := runWaitUntil(t, context.Background(), t.TempDir(), map[string]interface{}{
		"any_commands":     []string{"echo a 10%; false", "echo b 20%; false"},
		"interval_seconds": 1,
		"timeout_seconds":  1,
	})
	if result.Metadata["status"] != waitUntilNotMetStatus || !strings.Contains(result.Output, "$ echo a 10%; false\na 10%\n$ echo b 20%; false\nb 20%") {
		t.Fatalf("result = %+v", result)
	}
}

func TestWaitUntilRejectsInvalidParams(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"command or any_commands is required":               {"any_commands": []string{" "}},
		"stall_seconds requires log_file or status_command": {"command": "false", "stall_seconds": 5},
	}
	for want, params := range cases {
		if result := runWaitUntil(t, context.Background(), t.TempDir(), params); result.Success || result.Error != want {
			t.Errorf("result = %+v, want error %q", result, want)
		}
	}
}
