package quota

import (
	"testing"
	"time"
)

func TestParseLimit(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	tallinn, err := time.LoadLocation("Europe/Tallinn")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		msg  string
		want time.Time
	}{
		{"codex resets_at", `429 {"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_at":1797000000}}`, time.Unix(1797000000, 0)},
		{"codex resets_in_seconds", `{"error":{"type":"usage_limit_reached","resets_in_seconds":5400}}`, now.Add(90 * time.Minute)},
		{"claude weekly", "You've hit your weekly limit · resets Dec 11 at 5am (Europe/Tallinn)", time.Date(2026, 12, 11, 5, 0, 0, 0, tallinn)},
		{"claude session clock", "5-hour limit reached · resets 3pm (UTC)", time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)},
		{"claude clock rolls to tomorrow", "You've hit your limit · resets 9am (UTC)", time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)},
		{"claude epoch", "Claude AI usage limit reached|1797000000", time.Unix(1797000000, 0)},
		{"antigravity", "Antigravity: quota exceeded for model. Your quota will reset after 2h30m15s.", now.Add(2*time.Hour + 30*time.Minute + 15*time.Second)},
		{"retry after", "RESOURCE_EXHAUSTED: quota exceeded, retry after 45 seconds", now.Add(45 * time.Second)},
		{"try again in", "You've hit your usage limit. Try again in 2 days 3 hours.", now.Add(51 * time.Hour)},
		{"unknown reset", "insufficient_quota: You exceeded your current quota", time.Time{}},
		{"plain rate limit", "429 Too Many Requests: rate limit", now.Add(RateLimitBlock)},
		{"per-minute quota", "Gemini error (429): Quota exceeded for quota metric 'requests per minute'", now.Add(RateLimitBlock)},
		{"gemini resource exhausted", "Gemini error (429): Resource has been exhausted (e.g. check quota).", now.Add(RateLimitBlock)},
		{"long reset in seconds", "Gemini error (429): Your quota will reset after 18000s.", now.Add(5 * time.Hour)},
		{"daily quota next to per-minute", `You exceeded your current quota. Please retry in 14h2m5s. {"quotaId":"InputTokensPerMinute"}`, now.Add(14*time.Hour + 2*time.Minute + 5*time.Second)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, limited := ParseLimit(tc.msg, now)
			if !limited {
				t.Fatalf("not detected as limit")
			}
			if !got.Equal(tc.want) {
				t.Fatalf("reset = %v, want %v", got, tc.want)
			}
		})
	}
	if _, limited := ParseLimit("context deadline exceeded", now); limited {
		t.Fatal("non-limit error detected as limit")
	}
}

func TestRegistryExpiry(t *testing.T) {
	now := time.Now()
	r := NewRegistry()
	if _, blocked := r.BlockedUntil("anthropic", now); blocked {
		t.Fatal("empty registry blocked")
	}
	until := r.Record("openai-codex", now.Add(10*time.Minute), now)
	if got, blocked := r.BlockedUntil("openai-codex", now); !blocked || !got.Equal(until) {
		t.Fatalf("BlockedUntil = %v %v, want %v", got, blocked, until)
	}
	if _, blocked := r.BlockedUntil("openai-codex", now.Add(11*time.Minute)); blocked {
		t.Fatal("expired entry still blocked")
	}
	if got := r.Record("google", time.Time{}, now); !got.Equal(now.Add(DefaultBlock)) {
		t.Fatalf("unknown reset = %v, want default block", got)
	}
	if got := r.Record("google", now.Add(time.Minute), now); !got.Equal(now.Add(DefaultBlock)) {
		t.Fatalf("earlier reset replaced later one: %v", got)
	}
}

func TestRegistryClearShortKeepsLongBlocks(t *testing.T) {
	now := time.Now()
	r := NewRegistry()
	r.Record("google", now.Add(RateLimitBlock), now)
	r.Record("openai-codex", now.Add(RateLimitBlock+time.Second), now)
	r.ClearShort("google", now)
	r.ClearShort("openai-codex", now)
	if until, blocked := r.BlockedUntil("google", now); blocked {
		t.Fatalf("short block kept until %v", until)
	}
	if _, blocked := r.BlockedUntil("openai-codex", now); !blocked {
		t.Fatal("long block cleared")
	}
}
