package http

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/antigravitycli"
)

const (
	antigravityUsageSource   = "Antigravity CLI (agy -p /usage)"
	antigravityUsageCacheTTL = 5 * time.Minute
)

// antigravityUsageCache keeps the last `agy /usage` result so page loads and fallback checks don't spawn the CLI each time.
// WHY: each agy run takes seconds; the lock also makes concurrent callers share one fetch.
type antigravityUsageCache struct {
	mu        sync.Mutex
	fetch     func(context.Context) (antigravitycli.QuotaSummary, error)
	ttl       time.Duration
	summary   antigravitycli.QuotaSummary
	fetchedAt time.Time
	valid     bool
}

var antigravityUsage = &antigravityUsageCache{fetch: antigravitycli.FetchUsage, ttl: antigravityUsageCacheTTL}

func (c *antigravityUsageCache) get(ctx context.Context) (antigravitycli.QuotaSummary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && time.Since(c.fetchedAt) < c.ttl {
		return c.summary, nil
	}
	summary, err := c.fetch(ctx)
	if err != nil {
		return antigravitycli.QuotaSummary{}, err
	}
	c.summary = summary
	c.fetchedAt = time.Now()
	c.valid = true
	return summary, nil
}

func (c *antigravityUsageCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid = false
}

func (s *Server) antigravityUsageStatus(ctx context.Context) (ProviderUsageResponse, error) {
	response := ProviderUsageResponse{
		Provider:    string(config.ProviderGoogle),
		Source:      antigravityUsageSource,
		CheckedAt:   time.Now().UTC().Format(time.RFC3339),
		Refreshable: true,
	}

	if s.parentProxyAvailable() {
		return s.fetchParentProviderUsage(ctx, config.ProviderGoogle)
	}

	if !antigravitycli.IsAvailable() {
		response.Status = providerUsageStatusNotConfigured
		response.UsageLeftText = "Usage left unavailable - Antigravity CLI is not available. Install it with `" + strings.TrimSpace(antigravitycli.InstallCommand) + "`."
		return response, nil
	}

	summary, err := antigravityUsage.get(ctx)
	if err != nil {
		response.Status = providerUsageStatusUnavailable
		response.UsageLeftText = "Usage left unavailable - failed to read Antigravity usage. Brute will still surface quota errors when requests fail."
		response.Error = err.Error()
		return response, err
	}

	response.UsageBars = antigravityUsageBars(summary)
	if len(response.UsageBars) == 0 {
		response.Status = providerUsageStatusUnavailable
		response.UsageLeftText = "Usage left unavailable - Antigravity returned no weekly or 5h quota buckets."
		return response, nil
	}
	response.Status = providerUsageStatusAvailable
	response.UsageLeftText = antigravityUsageSummaryText(response.UsageBars)
	return response, nil
}

func antigravityUsageBars(summary antigravitycli.QuotaSummary) []ProviderUsageBar {
	now := time.Now()
	bars := make([]ProviderUsageBar, 0)
	for _, group := range summary.Groups {
		scope := antigravityModelScope(group.DisplayName)
		for _, bucket := range group.Buckets {
			windowLength, windowLabel, ok := antigravityWindow(bucket.Window)
			if !ok {
				continue
			}
			left := int(math.Round(clampPercent(bucket.RemainingFraction * 100)))
			used := 100 - left
			status := "ok"
			if left <= 0 {
				status = "limit_reached"
			}
			bar := ProviderUsageBar{
				Label:         antigravityGroupLabel(group.DisplayName) + " " + windowLabel,
				UsedPercent:   used,
				LeftPercent:   left,
				Status:        status,
				WindowSeconds: int64(windowLength / time.Second),
				LongTerm:      windowLength >= 24*time.Hour,
				ModelScope:    scope,
			}
			if resetAt, err := time.Parse(time.RFC3339, bucket.ResetTime); err == nil && resetAt.Unix() > 0 {
				bar.ResetsAt = resetAt.UTC().Format(time.RFC3339)
				bar.ResetText = providerUsageResetInText(resetAt, now)
			}
			bars = append(bars, bar)
		}
	}
	return bars
}

func antigravityGroupLabel(name string) string {
	name = strings.TrimSpace(name)
	if strings.HasSuffix(strings.ToLower(name), " models") {
		name = name[:len(name)-len(" models")]
	}
	return name
}

func antigravityModelScope(displayName string) []string {
	words := strings.FieldsFunc(strings.ToLower(antigravityGroupLabel(displayName)), func(r rune) bool {
		return r == ',' || r == '&' || r == '/' || unicode.IsSpace(r)
	})
	scope := make([]string, 0, len(words))
	for _, word := range words {
		if word != "and" {
			scope = append(scope, word)
		}
	}
	if len(scope) == 0 {
		return nil
	}
	return scope
}

func antigravityWindow(window string) (time.Duration, string, bool) {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "weekly":
		return 7 * 24 * time.Hour, "weekly", true
	case "5h":
		return 5 * time.Hour, "5h", true
	default:
		return 0, "", false
	}
}

func antigravityUsageSummaryText(bars []ProviderUsageBar) string {
	parts := make([]string, 0, len(bars))
	for _, bar := range bars {
		parts = append(parts, fmt.Sprintf("%s %d%% left", bar.Label, bar.LeftPercent))
	}
	return strings.Join(parts, " · ")
}
