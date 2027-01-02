package http

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/claudecli"
)

const (
	claudeCLIUsageSource   = "Claude CLI (claude -p /usage)"
	claudeCLIUsageCacheTTL = 5 * time.Minute
)

// claudeCLIUsageCache keeps the last `claude /usage` result per executable and config dir.
// WHY: each run takes several seconds; the lock also makes concurrent callers share one fetch.
type claudeCLIUsageCache struct {
	mu      sync.Mutex
	entries map[string]claudeCLIUsageEntry
}

type claudeCLIUsageEntry struct {
	windows   []claudecli.UsageWindow
	fetchedAt time.Time
}

var claudeUsage = &claudeCLIUsageCache{entries: map[string]claudeCLIUsageEntry{}}

func (c *claudeCLIUsageCache) get(ctx context.Context, key string, options claudecli.Options) ([]claudecli.UsageWindow, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok && time.Since(entry.fetchedAt) < claudeCLIUsageCacheTTL {
		return entry.windows, nil
	}
	windows, err := claudecli.FetchUsage(ctx, options, nil)
	if err != nil {
		return nil, err
	}
	c.entries[key] = claudeCLIUsageEntry{windows: windows, fetchedAt: time.Now()}
	return windows, nil
}

func (c *claudeCLIUsageCache) invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

func claudeCLIUsageCacheKey(options claudecli.Options) string {
	executable, err := claudecli.ResolveExecutable(options.Executable)
	if err != nil {
		executable = options.Executable
	}
	return executable + "|" + options.ConfigDir
}

func (s *Server) claudeCLIUsageStatus(ctx context.Context, providerType config.ProviderType) (ProviderUsageResponse, error) {
	response := ProviderUsageResponse{
		Provider:    string(providerType),
		Source:      claudeCLIUsageSource,
		CheckedAt:   time.Now().UTC().Format(time.RFC3339),
		Refreshable: true,
	}
	options := s.claudecliOptionsForRef(string(providerType))
	windows, err := claudeUsage.get(ctx, claudeCLIUsageCacheKey(options), options)
	if err != nil {
		return response, err
	}
	now := time.Now()
	response.UsageBars = claudeCLIUsageBars(windows, now)
	response.Status = providerUsageStatusAvailable
	response.UsageLeftText = claudeCLIUsageSummaryText(response.UsageBars)
	return response, nil
}

func claudeCLIUsageBars(windows []claudecli.UsageWindow, now time.Time) []ProviderUsageBar {
	bars := make([]ProviderUsageBar, 0, len(windows))
	for _, window := range windows {
		label, length := "Claude 5h", 5*time.Hour
		if window.Weekly {
			label, length = "Claude weekly", 7*24*time.Hour
		}
		used := int(math.Round(clampPercent(float64(window.UsedPercent))))
		left := 100 - used
		status := "ok"
		if left <= 0 {
			status = "limit_reached"
		}
		bar := ProviderUsageBar{
			Label:         label,
			UsedPercent:   used,
			LeftPercent:   left,
			Status:        status,
			WindowSeconds: int64(length / time.Second),
			LongTerm:      window.Weekly,
		}
		if window.ResetText != "" {
			bar.ResetText = "resets " + window.ResetText
		}
		bars = append(bars, bar)
	}
	return bars
}

func claudeCLIUsageSummaryText(bars []ProviderUsageBar) string {
	parts := make([]string, 0, len(bars))
	for _, bar := range bars {
		parts = append(parts, fmt.Sprintf("%s %d%% left", bar.Label, bar.LeftPercent))
	}
	return strings.Join(parts, " · ")
}
