package tools

import (
	"context"
	"encoding/json"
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
	if !strings.HasPrefix(result.Output, "condition not met yet after") || !strings.Contains(result.Output, "not yet") || !strings.Contains(result.Output, "Call wait_until again") {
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
