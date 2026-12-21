package promptcache

import (
	"context"
	"testing"
	"time"
)

func TestPolicyForKeepaliveBudget(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model, retention string
		observed                         time.Duration
		known, keepWarm                  bool
		ttl                              time.Duration
	}{
		{name: "claude cli defaults to an hour", provider: "anthropic", model: "claude-sonnet-4-5", known: true, ttl: time.Hour},
		{name: "claude instance reported five minutes", provider: "anthropic:work", observed: 5 * time.Minute, known: true, keepWarm: true, ttl: 5 * time.Minute},
		{name: "codex", provider: "openai_codex", model: "gpt-5.5", known: true, keepWarm: true, ttl: 5 * time.Minute},
		{name: "cursor", provider: "cursor", known: true, keepWarm: true, ttl: 5 * time.Minute},
		{name: "openai extended retention", provider: "openai", model: "gpt-5.4", known: true, ttl: 30 * time.Minute},
		{name: "openai gpt-6 default 30m ttl", provider: "openai", model: "gpt-6-luna", known: true, ttl: 30 * time.Minute},
		{name: "openai gpt-5.6 default 30m ttl", provider: "openai", model: "gpt-5.6-sol", known: true, ttl: 30 * time.Minute},
		{name: "openai in-memory retention", provider: "openai", model: "gpt-5.4", retention: "in_memory", known: true, keepWarm: true, ttl: 5 * time.Minute},
		{name: "openai model without cache", provider: "openai", model: "davinci-002"},
		{name: "unknown provider", provider: "lmstudio", model: "qwen"},
		{name: "fallback aggregate", provider: "fallback_chain:primary"},
		{name: "empty provider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, ok := PolicyFor(tc.provider, tc.model, tc.retention, tc.observed)
			if ok != tc.known || policy.TTL != tc.ttl || policy.KeepWarm() != tc.keepWarm {
				t.Fatalf("policy = %+v known=%v keepWarm=%v, want ttl %s known=%v keepWarm=%v", policy, ok, policy.KeepWarm(), tc.ttl, tc.known, tc.keepWarm)
			}
		})
	}
	if slice := (Policy{TTL: 5 * time.Minute}).Slice(); slice != 4*time.Minute {
		t.Fatalf("slice = %s, want 4m", slice)
	}
}

func TestSupportsPingOnlyForProfitableDirectReplays(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"openai", "gpt-5.4", true},
		{"openai", "openai/gpt-6", true},
		{"openai", "gpt-4.1", false},
		{"openai_codex", "gpt-5.5", false},
		{"anthropic", "claude-sonnet-4-5", false},
		{"cursor", "gpt-5.4", false},
		{"", "", false},
	} {
		if got := SupportsPing(tc.provider, tc.model); got != tc.want {
			t.Errorf("SupportsPing(%q, %q) = %v, want %v", tc.provider, tc.model, got, tc.want)
		}
	}
}

func TestTrackerGrantsAtMostMaxRefreshesPerContinuousWait(t *testing.T) {
	policy := Policy{TTL: 5 * time.Minute}
	now := time.Date(2026, time.December, 13, 12, 0, 0, 0, time.UTC)
	tracker := NewTracker()
	if got, clamped := tracker.Clamp("s1", policy, 90*time.Second, now); clamped || got != 90*time.Second {
		t.Fatalf("short wait = %s clamped=%v, want untouched", got, clamped)
	}
	for i := range MaxRefreshes {
		now = now.Add(4 * time.Minute)
		if got, clamped := tracker.Clamp("s1", policy, 30*time.Minute, now); !clamped || got != 4*time.Minute {
			t.Fatalf("clamp %d = %s clamped=%v, want a 4m slice", i, got, clamped)
		}
	}
	now = now.Add(4 * time.Minute)
	if got, clamped := tracker.Clamp("s1", policy, 30*time.Minute, now); clamped || got != 30*time.Minute {
		t.Fatalf("exhausted budget = %s clamped=%v, want the full wait", got, clamped)
	}
	now = now.Add(30 * time.Minute)
	if _, clamped := tracker.Clamp("s1", policy, 30*time.Minute, now); !clamped {
		t.Fatal("a gap longer than the cache lifetime must start a fresh budget")
	}
	tracker.Reset("s1")
	if _, clamped := tracker.Clamp("s1", Policy{TTL: time.Hour}, 30*time.Minute, now); clamped {
		t.Fatal("an hour-long cache needs no clamp")
	}
}

func TestClampWaitWithoutSessionPolicyIsPassThrough(t *testing.T) {
	if got, clamped := ClampWait(context.Background(), time.Hour); clamped || got != time.Hour {
		t.Fatalf("ClampWait = %s clamped=%v, want untouched", got, clamped)
	}
	WaitDone(context.Background())

	tracker := NewTracker()
	ctx := WithWait(context.Background(), Wait{SessionID: "s1", Policy: Policy{TTL: 5 * time.Minute}, Tracker: tracker})
	if got, clamped := ClampWait(ctx, time.Hour); !clamped || got != 4*time.Minute {
		t.Fatalf("ClampWait = %s clamped=%v, want 4m clamp", got, clamped)
	}
	WaitDone(ctx)
	if len(tracker.waits) != 0 {
		t.Fatalf("WaitDone left %d tracked waits", len(tracker.waits))
	}
}
