package http

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/claudecli"
)

func TestProviderUsageStatusForAnthropicPrefersClaudeCLIUsage(t *testing.T) {
	server := newAnthropicUsageTestServer(t)
	dir := t.TempDir()
	claudePath := filepath.Join(dir, "claude-usage")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = \"-p\" ] && [ \"$2\" = \"/usage\" ] || exit 2\n" +
		"echo 'Current week (all models): 11% used · resets Dec 11 at 5am (Europe/Tallinn)'\n"
	if err := os.WriteFile(claudePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.Providers[string(config.ProviderAnthropic)] = config.Provider{BinaryPath: claudePath}
	t.Setenv(claudeRateLimitsCachePathEnv, filepath.Join(dir, "missing.json"))

	usage := server.providerUsageStatus(context.Background(), config.ProviderAnthropic)
	if usage.Status != providerUsageStatusAvailable || usage.Source != claudeCLIUsageSource {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if len(usage.UsageBars) != 1 {
		t.Fatalf("usage bars = %+v, want one weekly bar", usage.UsageBars)
	}
	bar := usage.UsageBars[0]
	if bar.Label != "Claude weekly" || bar.UsedPercent != 11 || bar.LeftPercent != 89 || !bar.LongTerm {
		t.Fatalf("unexpected weekly bar: %+v", bar)
	}
	if !strings.Contains(bar.ResetText, "Dec 11 at 5am") {
		t.Fatalf("reset text = %q", bar.ResetText)
	}
}

func TestClaudeCLIUsageCacheReusesFreshResult(t *testing.T) {
	cache := &claudeCLIUsageCache{entries: map[string]claudeCLIUsageEntry{
		"key": {windows: nil, fetchedAt: time.Now()},
	}}
	if _, err := cache.get(context.Background(), "key", claudecli.Options{Executable: "/nonexistent/claude"}); err != nil {
		t.Fatalf("expected fresh cache entry to be reused without running claude: %v", err)
	}
}

func TestInvalidateProviderUsageCacheForcesFreshClaudeUsage(t *testing.T) {
	server := newAnthropicUsageTestServer(t)
	dir := t.TempDir()
	claudePath := filepath.Join(dir, "claude-usage")
	writeScript := func(percent string) {
		script := "#!/bin/sh\necho 'Current week (all models): " + percent + "% used · day 3 of 7 · resets Dec 18 at 5am (Europe/Tallinn)'\n"
		if err := os.WriteFile(claudePath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeScript("11")
	server.config.Providers[string(config.ProviderAnthropic)] = config.Provider{BinaryPath: claudePath}
	t.Setenv(claudeRateLimitsCachePathEnv, filepath.Join(dir, "missing.json"))

	usedPercent := func() int {
		usage := server.providerUsageStatus(context.Background(), config.ProviderAnthropic)
		if len(usage.UsageBars) != 1 {
			t.Fatalf("unexpected usage: %+v", usage)
		}
		return usage.UsageBars[0].UsedPercent
	}
	if got := usedPercent(); got != 11 {
		t.Fatalf("used = %d, want 11", got)
	}
	writeScript("30")
	if got := usedPercent(); got != 11 {
		t.Fatalf("used = %d, want cached 11", got)
	}
	server.invalidateProviderUsageCache(string(config.ProviderAnthropic))
	if got := usedPercent(); got != 30 {
		t.Fatalf("used = %d, want refreshed 30", got)
	}
}
