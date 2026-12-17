package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/promptcache"
)

func TestWaitUntilSplitsLongWaitToKeepCacheWarm(t *testing.T) {
	policy := promptcache.Policy{TTL: 250 * time.Millisecond}
	params := map[string]interface{}{"command": "echo not yet; exit 1", "interval_seconds": 1, "timeout_seconds": 60}

	t.Run("clamped wait returns pending with the remaining timeout", func(t *testing.T) {
		ctx := promptcache.WithWait(context.Background(), promptcache.Wait{SessionID: "s1", Policy: policy, Tracker: promptcache.NewTracker()})
		start := time.Now()
		result := runWaitUntil(t, ctx, t.TempDir(), params)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("clamped wait took %v", elapsed)
		}
		if !result.Success || result.Metadata["status"] != waitUntilPendingStatus {
			t.Fatalf("result = %+v", result)
		}
		remaining, _ := result.Metadata["remaining_seconds"].(int)
		if remaining < 50 || remaining > 60 {
			t.Fatalf("remaining_seconds = %v, want just under 60", result.Metadata["remaining_seconds"])
		}
		if !strings.HasPrefix(result.Output, "still waiting after") || !strings.Contains(result.Output, "timeout_seconds=") || !strings.Contains(result.Output, "not yet") {
			t.Fatalf("output = %q", result.Output)
		}
	})

	for name, newCtx := range map[string]func() context.Context{
		"no cache policy":  context.Background,
		"window exhausted": func() context.Context { return exhaustedWaitContext(policy) },
	} {
		t.Run(name+" waits the full timeout", func(t *testing.T) {
			ctx := newCtx()
			full := map[string]interface{}{"command": "echo not yet; exit 1", "interval_seconds": 1, "timeout_seconds": 1}
			start := time.Now()
			result := runWaitUntil(t, ctx, t.TempDir(), full)
			if !result.Success || !strings.HasPrefix(result.Output, "condition not met yet after") || result.Metadata["status"] != waitUntilNotMetStatus {
				t.Fatalf("result = %+v", result)
			}
			if elapsed := time.Since(start); elapsed < time.Second {
				t.Fatalf("returned after %v, want the full 1s timeout", elapsed)
			}
		})
	}
}

func TestWaitUntilFinalResultStartsFreshKeepaliveWindow(t *testing.T) {
	policy := promptcache.Policy{TTL: 250 * time.Millisecond}
	tracker := promptcache.NewTracker()
	ctx := exhaustedWaitContextWith(policy, tracker)
	result := runWaitUntil(t, ctx, t.TempDir(), map[string]interface{}{"command": "exit 0", "timeout_seconds": 60})
	if !result.Success {
		t.Fatalf("result = %+v", result)
	}
	if _, clamped := tracker.Clamp("s1", policy, time.Minute, time.Now()); !clamped {
		t.Fatal("a met condition must reset the keepalive window")
	}
}

func exhaustedWaitContext(policy promptcache.Policy) context.Context {
	return exhaustedWaitContextWith(policy, promptcache.NewTracker())
}

func exhaustedWaitContextWith(policy promptcache.Policy, tracker *promptcache.Tracker) context.Context {
	for range promptcache.MaxRefreshes {
		tracker.Clamp("s1", policy, time.Minute, time.Now())
	}
	return promptcache.WithWait(context.Background(), promptcache.Wait{SessionID: "s1", Policy: policy, Tracker: tracker})
}
