package http

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/fallback"
	"github.com/A2gent/brute/internal/llm/quota"
	"github.com/A2gent/brute/internal/logging"
)

// usageVerdict answers "can this provider serve a request right now".
// known separates "usage was read and is fine" from "usage could not be read":
// both let the provider be tried, but only the first is evidence that a limit reset.
// until is when a skipped provider is expected to have quota again (zero when unknown).
type usageVerdict struct {
	skip   bool
	known  bool
	reason string
	until  time.Time
}

// providerUsageVerdict is the single usage policy shared by the chain skipper, the run
// preflight and the automatic router, so they cannot disagree about a provider.
func (s *Server) providerUsageVerdict(ctx context.Context, providerRef string, model string) usageVerdict {
	provider := config.NormalizeProviderRef(providerRef)
	if provider == "" {
		return usageVerdict{}
	}
	if verdict, blocked := s.quotaBlockVerdict(provider); blocked {
		return verdict
	}
	usage, ok := s.readProviderUsage(ctx, provider)
	if !ok {
		return usageVerdict{}
	}
	return s.usageVerdictForModel(provider, usage, model)
}

func (s *Server) readProviderUsage(ctx context.Context, provider string) (ProviderUsageResponse, bool) {
	usage := s.providerUsageStatus(ctx, config.ProviderType(provider))
	// A probe cut off by its budget may have answered from a stale fallback source
	// (the Claude statusLine file can be hours old), so it proves nothing either way.
	return usage, ctx.Err() == nil
}

func (s *Server) usageVerdictForModel(provider string, usage ProviderUsageResponse, model string) usageVerdict {
	usage.UsageBars = usageBarsForModel(usage.UsageBars, model)
	now := time.Now()
	verdict := usageVerdict{known: usage.Status == providerUsageStatusAvailable}
	minBalance := s.config.Providers[provider].EffectiveMinBalancePercent()
	if reached, detail := providerUsageLimitReached(usage, now); reached {
		verdict.skip, verdict.reason = true, detail
	} else {
		verdict.skip, verdict.reason = providerUsageBelowMinBalance(usage, minBalance, now)
	}
	if verdict.skip {
		verdict.until = usageBarsResetAt(usage.UsageBars, minBalance, now)
	}
	return verdict
}

// usageBarsResetAt is the latest reset among the bars that block the provider.
func usageBarsResetAt(bars []ProviderUsageBar, minBalance int, now time.Time) time.Time {
	var latest time.Time
	for _, bar := range bars {
		if bar.Status != "limit_reached" && bar.LeftPercent > max(minBalance, 0) {
			continue
		}
		resetsAt, err := time.Parse(time.RFC3339, strings.TrimSpace(bar.ResetsAt))
		if err == nil && resetsAt.After(now) && resetsAt.After(latest) {
			latest = resetsAt
		}
	}
	return latest
}

func (s *Server) quotaRegistry() *quota.Registry {
	if s == nil || s.quotaBlocks == nil {
		return quota.Default
	}
	return s.quotaBlocks
}

// quotaBlockVerdict skips a provider that recently failed with a usage limit until it resets.
// WHY: usage probes are cached or unavailable for many providers; the failure itself is the
// freshest evidence, and without it every chain and job keeps launching into the limit.
func (s *Server) quotaBlockVerdict(provider string) (usageVerdict, bool) {
	until, blocked := s.quotaRegistry().BlockedUntil(provider, time.Now())
	if !blocked {
		return usageVerdict{}, false
	}
	return usageVerdict{skip: true, known: true, reason: quotaWaitReason(until), until: until}, true
}

func quotaWaitReason(until time.Time) string {
	return "waiting for quota until " + until.Format(time.RFC3339)
}

func usageBarsForModel(bars []ProviderUsageBar, model string) []ProviderUsageBar {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" || !slices.ContainsFunc(bars, func(bar ProviderUsageBar) bool { return usageBarNamesModel(bar, model) }) {
		return bars
	}
	kept := make([]ProviderUsageBar, 0, len(bars))
	for _, bar := range bars {
		if len(bar.ModelScope) == 0 || usageBarNamesModel(bar, model) {
			kept = append(kept, bar)
		}
	}
	return kept
}

func usageBarNamesModel(bar ProviderUsageBar, model string) bool {
	return slices.ContainsFunc(bar.ModelScope, func(family string) bool {
		family = strings.ToLower(strings.TrimSpace(family))
		return family != "" && strings.Contains(model, family)
	})
}

// fallbackNodeUsageSkipper adapts the shared usage policy to the chain client.
func (s *Server) fallbackNodeUsageSkipper() fallback.NodeSkipFunc {
	if s == nil {
		return nil
	}
	return s.fallbackNodeUsageSkip
}

func (s *Server) fallbackNodeUsageSkip(ctx context.Context, node fallback.Node) (bool, string, time.Time) {
	verdict := s.providerUsageVerdict(ctx, node.Name, node.Model)
	return verdict.skip, verdict.reason, verdict.until
}

// usageProbe remembers usage snapshots for one target resolution. Rules and chain
// nodes often share a provider, and a probe can be an HTTP call or a CLI run.
type usageProbe struct {
	server *Server
	usage  map[string]ProviderUsageResponse
}

func (s *Server) newUsageProbe() *usageProbe {
	return &usageProbe{server: s, usage: map[string]ProviderUsageResponse{}}
}

func (p *usageProbe) verdict(ctx context.Context, providerRef string, model string) usageVerdict {
	provider := config.NormalizeProviderRef(providerRef)
	if provider == "" {
		return usageVerdict{}
	}
	if verdict, blocked := p.server.quotaBlockVerdict(provider); blocked {
		return verdict
	}
	usage, ok := p.usage[provider]
	if !ok {
		// A probe cut off by the budget says nothing; a later step with a fresh
		// budget may still get a real answer.
		if usage, ok = p.server.readProviderUsage(ctx, provider); !ok {
			return usageVerdict{}
		}
		p.usage[provider] = usage
	}
	return p.server.usageVerdictForModel(provider, usage, model)
}

// invalidateUsageOnLimitFailure records the quota block of a provider whose request just
// failed with a usage-limit error and drops its cached usage snapshot.
// WHY: CLI usage is cached for minutes. A snapshot taken before the limit was hit
// keeps the router and other sessions sending work to the exhausted provider.
func (s *Server) invalidateUsageOnLimitFailure(providerRef string, reason string) {
	if s == nil || s.config == nil {
		return
	}
	resetAt, limited := quota.ParseLimit(reason, time.Now())
	if !limited {
		return
	}
	provider := config.NormalizeProviderRef(providerRef)
	s.recordQuotaBlock(provider, resetAt)
	if !s.invalidateProviderUsageCache(provider) {
		return
	}
	logging.Warn("Dropped cached usage of %s after a usage-limit failure: %s", provider, strings.TrimSpace(reason))
}

func (s *Server) invalidateProviderUsageCache(provider string) bool {
	switch {
	case config.IsClaudeProviderRef(provider):
		claudeUsage.invalidate(claudeCLIUsageCacheKey(s.claudecliOptionsForRef(provider)))
	case provider == string(config.ProviderGoogle):
		antigravityUsage.invalidate()
	default:
		return false
	}
	return true
}

// recordQuotaBlock returns the effective reset, or zero for refs that are not a single
// provider (chains are blocked through their nodes).
func (s *Server) recordQuotaBlock(provider string, resetAt time.Time) time.Time {
	if provider == "" || provider == string(config.ProviderFallback) || provider == string(config.ProviderAutoRouter) || config.IsFallbackAggregateRef(provider) {
		return time.Time{}
	}
	until := s.quotaRegistry().Record(provider, resetAt, time.Now())
	logging.Warn("Provider %s hit a usage limit; new work waits for quota until %s", provider, until.Format(time.RFC3339))
	return until
}
