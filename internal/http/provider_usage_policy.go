package http

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/fallback"
	"github.com/A2gent/brute/internal/logging"
)

// usageVerdict answers "can this provider serve a request right now".
// known separates "usage was read and is fine" from "usage could not be read":
// both let the provider be tried, but only the first is evidence that a limit reset.
type usageVerdict struct {
	skip   bool
	known  bool
	reason string
}

// providerUsageVerdict is the single usage policy shared by the chain skipper, the run
// preflight and the automatic router, so they cannot disagree about a provider.
func (s *Server) providerUsageVerdict(ctx context.Context, providerRef string, model string) usageVerdict {
	provider := config.NormalizeProviderRef(providerRef)
	if provider == "" {
		return usageVerdict{}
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
	if reached, detail := providerUsageLimitReached(usage, now); reached {
		verdict.skip, verdict.reason = true, detail
		return verdict
	}
	verdict.skip, verdict.reason = providerUsageBelowMinBalance(usage, s.config.Providers[provider].EffectiveMinBalancePercent(), now)
	return verdict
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

func (s *Server) fallbackNodeUsageSkip(ctx context.Context, node fallback.Node) (bool, string) {
	verdict := s.providerUsageVerdict(ctx, node.Name, node.Model)
	return verdict.skip, verdict.reason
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

// invalidateUsageOnLimitFailure drops the cached usage snapshot of a provider whose
// request just failed with a usage-limit error.
// WHY: CLI usage is cached for minutes. A snapshot taken before the limit was hit
// keeps the router and other sessions sending work to the exhausted provider.
func (s *Server) invalidateUsageOnLimitFailure(providerRef string, reason string) {
	if s == nil || s.config == nil || !fallback.IsUsageLimitError(reason) {
		return
	}
	provider := config.NormalizeProviderRef(providerRef)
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
