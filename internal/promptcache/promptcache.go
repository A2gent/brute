// Package promptcache holds what Brute knows about provider prompt-cache
// lifetimes and the budget for keeping a cache warm while a session waits.
package promptcache

import (
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/openaicodex"
)

const (
	ConservativeTTL = 5 * time.Minute
	ExtendedTTL     = 30 * time.Minute
	ClaudeCLITTL    = time.Hour

	// MetadataCacheTTLSeconds is the session metadata key holding the cache
	// lifetime the provider last reported.
	MetadataCacheTTLSeconds = "last_llm_cache_ttl_seconds"

	// WHY: a refresh costs a cache read (~0.1x input) while a lapse costs one
	// rewrite (~1.0-1.25x). Refreshing therefore pays off only for ~10 slices
	// of one wait (ski-rental); past that the lapse is the cheaper outcome.
	MaxRefreshes = 10
	// WHY: a fifth of the TTL (60s of 5m) covers model latency between the
	// moment a wait returns and the moment the next request reaches the cache.
	safetyMarginDivisor = 5
)

type Policy struct {
	TTL       time.Duration
	Estimated bool
}

func (p Policy) Slice() time.Duration {
	return p.TTL - p.TTL/safetyMarginDivisor
}

// KeepWarm reports whether the cache is short-lived enough for waits to
// outlast it. Long-lived caches survive every Brute wait on their own.
func (p Policy) KeepWarm() bool {
	return p.TTL > 0 && p.TTL < ExtendedTTL
}

// PolicyFor reports the prompt-cache lifetime of a provider/model, or false
// when the provider has no known cache. observedTTL is the lifetime the
// provider itself reported for this session, when it reports one.
func PolicyFor(provider, model, openAIRetention string, observedTTL time.Duration) (Policy, bool) {
	provider = config.NormalizeProviderRef(provider)
	switch {
	case provider == "":
		return Policy{}, false
	case config.IsClaudeProviderRef(provider):
		if observedTTL > 0 {
			return Policy{TTL: observedTTL}, true
		}
		// Claude refs run through Claude Code CLI, which writes 1h cache
		// entries for subscription logins; the first reported usage confirms
		// or corrects this (API-key logins may get 5m).
		return Policy{TTL: ClaudeCLITTL, Estimated: true}, true
	case provider == string(config.ProviderOpenAICodex):
		// OpenAI documents a 5-10 minute inactivity window, so use only the
		// conservative lower bound and label it as an estimate.
		return Policy{TTL: ConservativeTTL, Estimated: true}, true
	case provider == string(config.ProviderOpenAI):
		if !SupportsOpenAIPromptCache(model) {
			return Policy{}, false
		}
		if openaicodex.EffectivePromptCacheRetention(model, openAIRetention) == "24h" || openaicodex.UsesPromptCacheOptions(model) {
			// Extended retention keeps entries up to 24h; 30 minutes is the
			// lower bound shown so nobody is promised a 24h hit.
			return Policy{TTL: ExtendedTTL, Estimated: true}, true
		}
		return Policy{TTL: ConservativeTTL, Estimated: true}, true
	case provider == string(config.ProviderCursor):
		// Cursor reuses the underlying model-provider cache. TTL depends on the
		// routed backend (often ~5m for Anthropic-backed models), so use a
		// conservative five-minute estimate.
		return Policy{TTL: ConservativeTTL, Estimated: true}, true
	default:
		return Policy{}, false
	}
}

// ObservedTTL reads the provider-reported cache lifetime from session metadata.
func ObservedTTL(metadata map[string]interface{}) time.Duration {
	seconds, _ := metadata[MetadataCacheTTLSeconds].(float64)
	return time.Duration(seconds) * time.Second
}

// SupportsPing reports requests Brute sends itself and can replay profitably.
// CLI providers own their conversation; Codex cannot cap output, so a replay
// pays for full reasoning; older OpenAI models discount cache reads too little
// for MaxRefreshes replays to beat one rewrite.
func SupportsPing(provider, model string) bool {
	if config.NormalizeProviderRef(provider) != string(config.ProviderOpenAI) {
		return false
	}
	return hasModelPrefix(model, "gpt-5", "gpt-6")
}

func SupportsOpenAIPromptCache(model string) bool {
	return hasModelPrefix(model, "gpt-4o", "gpt-4.1", "gpt-4.5", "gpt-5", "gpt-6", "o1", "o3", "o4")
}

func hasModelPrefix(model string, prefixes ...string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(model, "/"); idx >= 0 {
		model = model[idx+1:]
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(model, prefix) {
			return true
		}
	}
	return false
}
