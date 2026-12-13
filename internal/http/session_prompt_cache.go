package http

import (
	"context"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/promptcache"
	"github.com/A2gent/brute/internal/session"
)

func promptCachePolicy(cfg *config.Config, provider, model string, observedTTL time.Duration) (promptcache.Policy, bool) {
	retention := ""
	if cfg != nil {
		retention = cfg.Providers[config.NormalizeProviderRef(provider)].PromptCacheRetention
	}
	return promptcache.PolicyFor(provider, model, retention, observedTTL)
}

// sessionObservedTTL returns the cache lifetime last reported for provider.
func sessionObservedTTL(sess *session.Session, provider string) time.Duration {
	if config.NormalizeProviderRef(provider) != config.NormalizeProviderRef(sessionMetadataString(sess.Metadata, "last_llm_provider")) {
		return 0
	}
	return promptcache.ObservedTTL(sess.Metadata)
}

func sessionPromptCache(sess *session.Session, cfg *config.Config) *PromptCachePayload {
	if sess == nil || sess.Metadata == nil {
		return nil
	}
	lastRequestAt, err := time.Parse(time.RFC3339Nano, sessionMetadataString(sess.Metadata, "last_llm_request_at"))
	if err != nil {
		return nil
	}
	provider := config.NormalizeProviderRef(sessionMetadataString(sess.Metadata, "last_llm_provider"))
	model := sessionMetadataString(sess.Metadata, "last_llm_model")
	policy, ok := promptCachePolicy(cfg, provider, model, promptcache.ObservedTTL(sess.Metadata))
	if !ok {
		return nil
	}

	cachedTokens := int(metadataNumber(sess.Metadata, "last_llm_cached_input_tokens"))
	return &PromptCachePayload{
		Provider:          provider,
		Model:             model,
		LastRequestAt:     lastRequestAt,
		ExpiresAt:         lastRequestAt.Add(policy.TTL),
		TTLSeconds:        int(policy.TTL.Seconds()),
		CachedInputTokens: cachedTokens,
		HitObserved:       cachedTokens > 0,
		Estimated:         policy.Estimated,
	}
}

// sessionKeepalivePolicy picks the cache policy of the provider serving sess.
// WHY: last_llm_* is written only after an LLM call returns, and a CLI turn is
// one call, so the session's own selection must work on the very first turn.
func (s *Server) sessionKeepalivePolicy(sess *session.Session) (promptcache.Policy, bool) {
	if s == nil || sess == nil || sess.Metadata == nil {
		return promptcache.Policy{}, false
	}
	for _, keys := range [][2]string{
		{"provider", "model"},
		{"fallback_active_provider", "fallback_active_model"},
		{"routed_provider", "routed_model"},
		{"last_llm_provider", "last_llm_model"},
	} {
		provider := sessionMetadataString(sess.Metadata, keys[0])
		policy, ok := promptCachePolicy(s.config, provider, sessionMetadataString(sess.Metadata, keys[1]), sessionObservedTTL(sess, provider))
		if ok {
			return policy, true
		}
		// WHY: an active fallback node or routed provider without a cache
		// must not inherit the stale policy of an earlier last_llm_provider.
		if provider != "" && keys[0] != "provider" {
			return promptcache.Policy{}, false
		}
	}
	return promptcache.Policy{}, false
}

func (s *Server) withPromptCacheWait(ctx context.Context, sess *session.Session) context.Context {
	policy, ok := s.sessionKeepalivePolicy(sess)
	if !ok {
		return ctx
	}
	return promptcache.WithWait(ctx, promptcache.Wait{SessionID: sess.ID, Policy: policy})
}

func sessionMetadataString(metadata map[string]interface{}, key string) string {
	raw, _ := metadata[key].(string)
	return strings.TrimSpace(raw)
}
