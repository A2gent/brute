package http

import (
	"context"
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
func (s *Server) providerUsageVerdict(ctx context.Context, providerRef string) usageVerdict {
	provider := config.NormalizeProviderRef(providerRef)
	if provider == "" {
		return usageVerdict{}
	}
	usage := s.providerUsageStatus(ctx, config.ProviderType(provider))
	// A probe cut off by its budget may have answered from a stale fallback source
	// (the Claude statusLine file can be hours old), so it proves nothing either way.
	if ctx.Err() != nil {
		return usageVerdict{}
	}
	now := time.Now()
	verdict := usageVerdict{known: usage.Status == providerUsageStatusAvailable}
	if reached, detail := providerUsageLimitReached(usage, now); reached {
		verdict.skip, verdict.reason = true, detail
		return verdict
	}
	verdict.skip, verdict.reason = providerUsageBelowMinBalance(usage, s.config.Providers[provider].EffectiveMinBalancePercent(), now)
	return verdict
}

// fallbackNodeUsageSkipper adapts the shared usage policy to the chain client.
func (s *Server) fallbackNodeUsageSkipper() fallback.NodeSkipFunc {
	if s == nil {
		return nil
	}
	return s.fallbackNodeUsageSkip
}

func (s *Server) fallbackNodeUsageSkip(ctx context.Context, node fallback.Node) (bool, string) {
	verdict := s.providerUsageVerdict(ctx, node.Name)
	return verdict.skip, verdict.reason
}

// usageProbe remembers verdicts for one target resolution. Rules and chain nodes
// often share a provider, and a probe can be an HTTP call or a CLI run.
type usageProbe struct {
	server   *Server
	verdicts map[string]usageVerdict
}

func (s *Server) newUsageProbe() *usageProbe {
	return &usageProbe{server: s, verdicts: map[string]usageVerdict{}}
}

func (p *usageProbe) verdict(ctx context.Context, providerRef string) usageVerdict {
	key := config.NormalizeProviderRef(providerRef)
	if verdict, ok := p.verdicts[key]; ok {
		return verdict
	}
	verdict := p.server.providerUsageVerdict(ctx, key)
	// A probe cut off by the budget says nothing; a later step with a fresh
	// budget may still get a real answer.
	if ctx.Err() == nil {
		p.verdicts[key] = verdict
	}
	return verdict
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
