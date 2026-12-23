package agent

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/claudecli"
	"github.com/A2gent/brute/internal/session"
)

func llmTimingMetadata(startedAt, completedAt time.Time, provider, model string, extra ...map[string]interface{}) map[string]interface{} {
	if completedAt.Before(startedAt) {
		completedAt = startedAt
	}
	metadata := map[string]interface{}{
		"llm_duration_ms":  completedAt.Sub(startedAt).Milliseconds(),
		"llm_started_at":   startedAt.UTC().Format(time.RFC3339Nano),
		"llm_completed_at": completedAt.UTC().Format(time.RFC3339Nano),
	}
	if trimmedProvider := strings.TrimSpace(provider); trimmedProvider != "" {
		metadata["llm_provider"] = trimmedProvider
	}
	if trimmedModel := strings.TrimSpace(model); trimmedModel != "" {
		metadata["llm_model"] = trimmedModel
	}
	for _, values := range extra {
		for key, value := range values {
			metadata[key] = value
		}
	}
	return metadata
}

func (a *Agent) addTokenUsageMetadata(sess *session.Session, usage llm.TokenUsage) {
	if sess == nil {
		return
	}
	if a.config.ContextWindow > 0 {
		metadataSetFloat(sess, metadataContextWindow, float64(a.config.ContextWindow))
	}

	// Get previous context size before updating
	prevContext := metadataFloat(sess.Metadata, metadataCurrentContextTokens)

	// Billed totals: providers charge the full input on every request, so sum the
	// raw counts. This is what the real spend and prompt-cache hit rate are
	// computed from (cached_input_tokens / input_tokens).
	metadataSetFloat(sess, metadataBilledInputTokens, metadataFloat(sess.Metadata, metadataBilledInputTokens)+float64(usage.InputTokens))
	if usage.CachedInputTokens > 0 {
		metadataSetFloat(sess, metadataBilledCachedInputTokens, metadataFloat(sess.Metadata, metadataBilledCachedInputTokens)+float64(usage.CachedInputTokens))
	}

	// OutputTokens are new tokens generated in this step - accumulate them
	metadataSetFloat(sess, metadataTotalOutputTokens, metadataFloat(sess.Metadata, metadataTotalOutputTokens)+float64(usage.OutputTokens))
	if usage.CachedInputTokens > 0 {
		metadataSetFloat(sess, metadataTotalCachedTokens, metadataFloat(sess.Metadata, metadataTotalCachedTokens)+float64(usage.CachedInputTokens))
	}
	if usage.ReasoningTokens > 0 {
		metadataSetFloat(sess, metadataTotalReasoningTokens, metadataFloat(sess.Metadata, metadataTotalReasoningTokens)+float64(usage.ReasoningTokens))
	}

	// CLI providers may bill several internal turns in one result. Context uses
	// the latest turn, not that aggregate (nor just its uncached suffix).
	contextTokens := usage.ContextTokens
	if contextTokens < 0 {
		// A multi-turn CLI result without per-turn usage cannot give occupancy.
		metadataSetFloat(sess, metadataCurrentContextTokens, 0)
		return
	}
	if contextTokens == 0 {
		contextTokens = usage.InputTokens
	}
	metadataSetFloat(sess, metadataCurrentContextTokens, float64(contextTokens))

	// For total_input_tokens, we track cumulative input by calculating the delta:
	// new tokens = current input - previous context size
	if prevContext == 0 {
		// First call includes the system prompt.
		metadataSetFloat(sess, metadataTotalInputTokens, float64(contextTokens))
	} else {
		// Subsequent calls - add only the delta (new user message + new output from previous step)
		deltaTokens := float64(contextTokens) - prevContext
		if deltaTokens > 0 {
			metadataSetFloat(sess, metadataTotalInputTokens, metadataFloat(sess.Metadata, metadataTotalInputTokens)+deltaTokens)
		}
	}
}

// llmUsageMetadata snapshots one request's billed token counts onto the
// assistant message so per-request spend and cache hits stay reconstructible
// from the transcript (session totals only keep aggregates).
func llmUsageMetadata(usage llm.TokenUsage) map[string]interface{} {
	return map[string]interface{}{
		"input_tokens":        usage.InputTokens,
		"cached_input_tokens": usage.CachedInputTokens,
		"output_tokens":       usage.OutputTokens,
		"reasoning_tokens":    usage.ReasoningTokens,
	}
}

func metadataFloat(metadata map[string]interface{}, key string) float64 {
	if metadata == nil {
		return 0
	}
	value, ok := metadata[key]
	if !ok || value == nil {
		return 0
	}
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case int32:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f
	default:
		return 0
	}
}

func recordLLMRequestMetadata(sess *session.Session, requestAt time.Time, provider, model string, usage llm.TokenUsage) {
	if sess == nil {
		return
	}
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if sess.Metadata != nil {
		// Fallback traces identify the provider that actually served the response.
		if active, ok := sess.Metadata["fallback_active_provider"].(string); ok && strings.TrimSpace(active) != "" {
			provider = strings.TrimSpace(active)
			if activeModel, ok := sess.Metadata["fallback_active_model"].(string); ok && strings.TrimSpace(activeModel) != "" {
				model = strings.TrimSpace(activeModel)
			}
		}
	}
	if previous, _ := sess.Metadata[metadataLastLLMProvider].(string); previous != provider {
		delete(sess.Metadata, metadataLastLLMCacheTTLSeconds)
	}
	if usage.CacheTTLSeconds > 0 {
		metadataSetFloat(sess, metadataLastLLMCacheTTLSeconds, float64(usage.CacheTTLSeconds))
	}
	metadataSetString(sess, metadataLastLLMRequestAt, requestAt.UTC().Format(time.RFC3339Nano))
	metadataSetString(sess, metadataLastLLMProvider, provider)
	metadataSetString(sess, metadataLastLLMModel, model)
	metadataSetFloat(sess, metadataLastLLMInputTokens, float64(usage.InputTokens))
	metadataSetFloat(sess, metadataLastLLMCachedInputTokens, float64(usage.CachedInputTokens))
}

func metadataSetFloat(sess *session.Session, key string, value float64) {
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	sess.Metadata[key] = value
}

func metadataSetString(sess *session.Session, key string, value string) {
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	sess.Metadata[key] = value
}

func lastResponseIDForStatefulRequest(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	raw, _ := sess.Metadata[metadataLastResponseID].(string)
	return strings.TrimSpace(raw)
}

func lastProviderSessionIdentityForRequest(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	raw, _ := sess.Metadata[metadataProviderSessionIdentity].(string)
	return strings.TrimSpace(raw)
}

func lastProviderSessionCursorForRequest(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	raw, _ := sess.Metadata[metadataProviderSessionCursor].(string)
	return strings.TrimSpace(raw)
}

func (a *Agent) saveProviderSessionCursor(sess *session.Session, cursor string) map[string]interface{} {
	cursor = strings.TrimSpace(cursor)
	if !a.config.UseProviderSession || cursor == "" {
		return nil
	}
	identity := strings.TrimSpace(a.config.ProviderSessionIdentity)
	rawCursor := cursor
	if identity != "" {
		rawCursor = claudecli.UnbindProviderSessionCursor(identity, cursor)
	}
	marker := map[string]interface{}{messageMetadataProviderSessionCursor: rawCursor}
	metadataSetString(sess, metadataProviderSessionCursor, rawCursor)
	if identity != "" {
		marker[messageMetadataProviderSessionIdentity] = identity
		metadataSetString(sess, metadataProviderSessionIdentity, identity)
	}
	return marker
}

func (a *Agent) markStoppedProviderSession(sess *session.Session, acc *runtimeObservabilityAccumulator) {
	cursor, caughtUp := acc.providerSessionState()
	marker := a.saveProviderSessionCursor(sess, cursor)
	if !caughtUp || len(marker) == 0 || len(sess.Messages) == 0 {
		return
	}
	last := &sess.Messages[len(sess.Messages)-1]
	if last.Metadata == nil {
		last.Metadata = make(map[string]interface{}, len(marker))
	}
	for key, value := range marker {
		last.Metadata[key] = value
	}
	sess.MarkMessageChanged(last.ID)
	a.mergeFreshSessionState(sess)
}

func messagesAfterProviderSessionCursor(messages []session.Message, cursor string) []session.Message {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return messages
	}
	for i := len(messages) - 1; i >= 0; i-- {
		raw, _ := messages[i].Metadata[messageMetadataProviderSessionCursor].(string)
		if strings.TrimSpace(raw) == cursor {
			if i+1 >= len(messages) {
				return nil
			}
			return messages[i+1:]
		}
	}
	return messages
}

func messagesAfterResponseID(messages []session.Message, responseID string) []session.Message {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return messages
	}
	for i := len(messages) - 1; i >= 0; i-- {
		raw, _ := messages[i].Metadata[messageMetadataResponseID].(string)
		if strings.TrimSpace(raw) == responseID {
			if i+1 >= len(messages) {
				return nil
			}
			return messages[i+1:]
		}
	}
	return messages
}
