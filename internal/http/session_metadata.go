// session_metadata.go keeps shared session metadata helpers together after splitting server.go.
package http

import (
	"fmt"
	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"maps"
	"strings"
	"time"
)

const (
	sessionLinkTypeReview       = "review"
	sessionLinkTypeContinuation = "continuation"
	sessionQueueModeSerial      = "serial"
	sessionQueueModeMetadataKey = "queue_mode"
	sessionQueueAutoStartKey    = "queue_auto_start"
	sessionQueuePausedKey       = "queue_paused"
	// Named queue of the loop that created the session; empty means the project default queue.
	sessionQueueNameKey = "queue_name"
	// WHY: Marks investigation/decision sessions so Caesar can pin them after completion
	// as a feedback reminder above ordinary fix-it runs.
	sessionNeedsFeedbackKey = "needs_feedback"
)

func sessionNeedsFeedbackFromMetadata(metadata map[string]interface{}) bool {
	if metadata == nil {
		return false
	}
	raw, ok := metadata[sessionNeedsFeedbackKey]
	if !ok {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func sessionNeedsFeedback(sess *session.Session) bool {
	if sess == nil {
		return false
	}
	return sessionNeedsFeedbackFromMetadata(sess.Metadata)
}

func setSessionNeedsFeedback(sess *session.Session, enabled bool) {
	if sess == nil {
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	if enabled {
		sess.Metadata[sessionNeedsFeedbackKey] = true
		return
	}
	delete(sess.Metadata, sessionNeedsFeedbackKey)
}

func sessionQueueMode(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	raw, ok := sess.Metadata[sessionQueueModeMetadataKey].(string)
	if !ok {
		return ""
	}
	mode, err := normalizeSessionQueueMode(raw)
	if err != nil {
		return ""
	}
	return mode
}

func sessionQueueAutoStart(sess *session.Session) bool {
	if sess == nil || sess.Metadata == nil {
		return false
	}
	raw, ok := sess.Metadata[sessionQueueAutoStartKey]
	if !ok {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func sessionIsSerialQueuedAutoRun(sess *session.Session) bool {
	return sessionQueueMode(sess) == sessionQueueModeSerial && sessionQueueAutoStart(sess)
}

func sessionQueueName(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	raw, ok := sess.Metadata[sessionQueueNameKey].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(raw)
}

func setSessionQueueName(sess *session.Session, name string) {
	if sess == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		delete(sess.Metadata, sessionQueueNameKey)
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	sess.Metadata[sessionQueueNameKey] = name
}

func sessionIsQueuePaused(sess *session.Session) bool {
	if sess == nil || sess.Metadata == nil {
		return false
	}
	raw, ok := sess.Metadata[sessionQueuePausedKey]
	if !ok {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func setSessionQueuePaused(sess *session.Session, paused bool) {
	if sess == nil {
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	if paused {
		sess.Metadata[sessionQueuePausedKey] = true
		return
	}
	delete(sess.Metadata, sessionQueuePausedKey)
}

func (s *Server) applyProviderTraceToSession(sess *session.Session, targetProvider config.ProviderType, trace *agent.ProviderTraceEvent) {
	if sess == nil || trace == nil {
		return
	}
	patch := map[string]interface{}{}

	if shouldPersistProviderFailure(trace.Phase) {
		appendSessionProviderFailure(sess, trace)
		patch[providerFailuresMetadataKey] = sess.Metadata[providerFailuresMetadataKey]
		// Retry-layer traces of a plain provider carry no provider name.
		s.invalidateUsageOnLimitFailure(firstNonEmpty(trace.Provider, string(targetProvider)), trace.Reason)
	}
	if phase := strings.TrimSpace(trace.Phase); phase == "completed" || phase == "retry_layer_completed" {
		s.quotaRegistry().ClearShort(firstNonEmpty(trace.Provider, string(targetProvider)), time.Now())
	}

	if config.IsFallbackAggregateRef(string(targetProvider)) || targetProvider == config.ProviderFallback {
		switch strings.TrimSpace(trace.Phase) {
		case "provider_selected":
			if setSessionFallbackActiveNode(sess, trace) {
				patch[fallbackActiveProviderMetadataKey] = sess.Metadata[fallbackActiveProviderMetadataKey]
				patch[fallbackActiveModelMetadataKey] = sess.Metadata[fallbackActiveModelMetadataKey]
			}
		case "completed":
			if trace.NodeIndex > 0 {
				setSessionFallbackStartIndex(sess, targetProvider, trace.NodeIndex-1)
				patch[fallbackProgressMetadataKey] = sess.Metadata[fallbackProgressMetadataKey]
			}
			if setSessionFallbackActiveNode(sess, trace) {
				patch[fallbackActiveProviderMetadataKey] = sess.Metadata[fallbackActiveProviderMetadataKey]
				patch[fallbackActiveModelMetadataKey] = sess.Metadata[fallbackActiveModelMetadataKey]
			}
		case "switching_provider":
			if trace.NodeIndex > 0 {
				setSessionFallbackStartIndex(sess, targetProvider, trace.NodeIndex)
				patch[fallbackProgressMetadataKey] = sess.Metadata[fallbackProgressMetadataKey]
			}
		case "skipped_usage_limit":
			if recordSessionFallbackUsageSkip(sess, targetProvider, trace.NodeIndex-1) {
				patch[fallbackUsageSkippedMetadataKey] = sess.Metadata[fallbackUsageSkippedMetadataKey]
			}
		}
	}

	// Patch only trace keys: a full-row Save mid-call would overwrite out-of-band
	// question/status writes (e.g. MCP question tool parking input_required).
	if len(patch) > 0 && s.sessionManager != nil {
		if err := s.sessionManager.SaveMetadataKeys(sess.ID, patch); err != nil {
			logging.Warn("Failed to persist provider trace metadata: %v", err)
		}
	}
}

func isRoutingOnlyProviderRef(ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	return ref == string(config.ProviderAutoRouter) || config.IsFallbackAggregateRef(ref) || strings.HasPrefix(ref, "fallback_chain:")
}

// sessionAnsweringLLMForContext picks the provider/model whose window should be shown in the UI
// when the configured session provider is a router or fallback chain aggregate.
func sessionAnsweringLLMForContext(
	sess *session.Session,
	configuredProvider, configuredModel,
	fallbackActiveProvider, fallbackActiveModel,
	routedProvider, routedModel string,
) (string, string) {
	if fallbackActiveProvider != "" {
		return fallbackActiveProvider, fallbackActiveModel
	}
	if routedProvider != "" && !isRoutingOnlyProviderRef(routedProvider) {
		return routedProvider, routedModel
	}
	if sess != nil && sess.Metadata != nil {
		lastProvider := strings.TrimSpace(sessionMetadataString(sess.Metadata, "last_llm_provider"))
		lastModel := strings.TrimSpace(sessionMetadataString(sess.Metadata, "last_llm_model"))
		if lastProvider != "" && !isRoutingOnlyProviderRef(lastProvider) {
			return lastProvider, lastModel
		}
	}
	if configuredProvider != "" && !isRoutingOnlyProviderRef(configuredProvider) {
		return configuredProvider, configuredModel
	}
	return "", ""
}

func sessionProviderAndModel(sess *session.Session) (string, string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}

	provider := ""
	model := ""
	if rawProvider, ok := sess.Metadata["provider"]; ok {
		if v, ok := rawProvider.(string); ok {
			provider = strings.TrimSpace(v)
		}
	}
	if rawModel, ok := sess.Metadata["model"]; ok {
		if v, ok := rawModel.(string); ok {
			model = strings.TrimSpace(v)
		}
	}

	return provider, model
}

func sessionReasoningEffort(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	effort, _ := sess.Metadata["reasoning_effort"].(string)
	return strings.TrimSpace(effort)
}

const sessionTaskEffortMetadataKey = "task_effort"

func sessionTaskEffort(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	raw, _ := sess.Metadata[sessionTaskEffortMetadataKey].(string)
	effort, err := config.NormalizeSessionTaskEffort(raw)
	if err != nil {
		return ""
	}
	return effort
}

func normalizeSessionLinkType(raw string) (string, error) {
	normalized := strings.TrimSpace(strings.ToLower(raw))
	if normalized == "" {
		return "", nil
	}
	switch normalized {
	case sessionLinkTypeReview, sessionLinkTypeContinuation:
		return normalized, nil
	default:
		return "", fmt.Errorf("invalid link_type: %s", raw)
	}
}

func sessionLinkType(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	value, ok := sess.Metadata["link_type"].(string)
	if !ok {
		return ""
	}
	normalized, err := normalizeSessionLinkType(value)
	if err != nil {
		return ""
	}
	return normalized
}

func sessionFallbackActiveProviderAndModel(sess *session.Session) (string, string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}

	provider := ""
	model := ""
	if rawProvider, ok := sess.Metadata[fallbackActiveProviderMetadataKey]; ok {
		if v, ok := rawProvider.(string); ok {
			provider = strings.TrimSpace(v)
		}
	}
	if rawModel, ok := sess.Metadata[fallbackActiveModelMetadataKey]; ok {
		if v, ok := rawModel.(string); ok {
			model = strings.TrimSpace(v)
		}
	}

	return provider, model
}

func sessionRoutedProviderAndModel(sess *session.Session) (string, string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}

	provider := ""
	model := ""
	if rawProvider, ok := sess.Metadata["routed_provider"]; ok {
		if v, ok := rawProvider.(string); ok {
			provider = strings.TrimSpace(v)
		}
	}
	if rawModel, ok := sess.Metadata["routed_model"]; ok {
		if v, ok := rawModel.(string); ok {
			model = strings.TrimSpace(v)
		}
	}

	return provider, model
}

func sessionRoutingRuleAndReason(sess *session.Session) (string, string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}
	rule, _ := sess.Metadata["routed_rule"].(string)
	reason, _ := sess.Metadata["routed_reason"].(string)
	return strings.TrimSpace(rule), strings.TrimSpace(reason)
}

func setSessionRoutedProviderAndModel(sess *session.Session, requestedProvider config.ProviderType, routedProvider config.ProviderType, routedModel string, routedRule string, routedReason string) bool {
	if sess == nil {
		return false
	}
	if sess.Metadata == nil {
		sess.Metadata = make(map[string]interface{})
	}

	changed := false
	// An explicit provider override clears its stale Jev effort routing event;
	// initial Jev decisions for a fixed provider remain sticky session metadata.
	if requestedProvider != config.ProviderAutoRouter && (routedRule != jevEffortRoutingRule || sessionReasoningEffort(sess) != "") {
		for _, key := range []string{"routed_provider", "routed_model", "routed_rule", "routed_reason"} {
			if _, ok := sess.Metadata[key]; ok {
				delete(sess.Metadata, key)
				changed = true
			}
		}
		return changed
	}

	nextProvider := strings.TrimSpace(string(routedProvider))
	nextModel := strings.TrimSpace(routedModel)
	nextRule := strings.TrimSpace(routedRule)
	nextReason := strings.TrimSpace(routedReason)

	currentProvider, _ := sess.Metadata["routed_provider"].(string)
	currentModel, _ := sess.Metadata["routed_model"].(string)
	currentRule, _ := sess.Metadata["routed_rule"].(string)
	currentReason, _ := sess.Metadata["routed_reason"].(string)

	if strings.TrimSpace(currentProvider) != nextProvider {
		if nextProvider == "" {
			delete(sess.Metadata, "routed_provider")
		} else {
			sess.Metadata["routed_provider"] = nextProvider
		}
		changed = true
	}

	if strings.TrimSpace(currentModel) != nextModel {
		if nextModel == "" {
			delete(sess.Metadata, "routed_model")
		} else {
			sess.Metadata["routed_model"] = nextModel
		}
		changed = true
	}

	if strings.TrimSpace(currentRule) != nextRule {
		if nextRule == "" {
			delete(sess.Metadata, "routed_rule")
		} else {
			sess.Metadata["routed_rule"] = nextRule
		}
		changed = true
	}

	if strings.TrimSpace(currentReason) != nextReason {
		if nextReason == "" {
			delete(sess.Metadata, "routed_reason")
		} else {
			sess.Metadata["routed_reason"] = nextReason
		}
		changed = true
	}

	return changed
}

func storageSessionProviderAndModel(sess *storage.Session) (string, string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}

	provider := ""
	model := ""
	if rawProvider, ok := sess.Metadata["provider"]; ok {
		if v, ok := rawProvider.(string); ok {
			provider = strings.TrimSpace(v)
		}
	}
	if rawModel, ok := sess.Metadata["model"]; ok {
		if v, ok := rawModel.(string); ok {
			model = strings.TrimSpace(v)
		}
	}

	return provider, model
}

func storageSessionRoutedProviderAndModel(sess *storage.Session) (string, string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}

	provider := ""
	model := ""
	if rawProvider, ok := sess.Metadata["routed_provider"]; ok {
		if v, ok := rawProvider.(string); ok {
			provider = strings.TrimSpace(v)
		}
	}
	if rawModel, ok := sess.Metadata["routed_model"]; ok {
		if v, ok := rawModel.(string); ok {
			model = strings.TrimSpace(v)
		}
	}

	return provider, model
}

func sessionTotalTokens(sess *session.Session) int {
	if sess == nil || sess.Metadata == nil {
		return 0
	}
	input := metadataNumber(sess.Metadata, "total_input_tokens") + metadataNumber(sess.Metadata, "provisional_input_tokens")
	output := metadataNumber(sess.Metadata, "total_output_tokens") + metadataNumber(sess.Metadata, "provisional_output_tokens")
	total := int(input + output)
	if total < 0 {
		return 0
	}
	return total
}

func sessionInputOutputTokens(sess *session.Session) (int, int) {
	if sess == nil || sess.Metadata == nil {
		return 0, 0
	}
	input := int(metadataNumber(sess.Metadata, "total_input_tokens") + metadataNumber(sess.Metadata, "provisional_input_tokens"))
	output := int(metadataNumber(sess.Metadata, "total_output_tokens") + metadataNumber(sess.Metadata, "provisional_output_tokens"))
	if input < 0 {
		input = 0
	}
	if output < 0 {
		output = 0
	}
	return input, output
}

func storageSessionTotalTokens(sess *storage.Session) int {
	if sess == nil || sess.Metadata == nil {
		return 0
	}
	input := metadataNumber(sess.Metadata, "total_input_tokens") + metadataNumber(sess.Metadata, "provisional_input_tokens")
	output := metadataNumber(sess.Metadata, "total_output_tokens") + metadataNumber(sess.Metadata, "provisional_output_tokens")
	total := int(input + output)
	if total < 0 {
		return 0
	}
	return total
}

func sessionRunDurationSeconds(createdAt time.Time, updatedAt time.Time, status string) int64 {
	end := updatedAt
	if strings.EqualFold(strings.TrimSpace(status), string(session.StatusRunning)) {
		end = time.Now()
	}
	if end.Before(createdAt) {
		return 0
	}
	return int64(end.Sub(createdAt).Seconds())
}

const providerFailuresMetadataKey = "provider_failures"

const fallbackProgressMetadataKey = "fallback_progress"

const fallbackActiveProviderMetadataKey = "fallback_active_provider"

const fallbackActiveModelMetadataKey = "fallback_active_model"

func shouldPersistProviderFailure(phase string) bool {
	switch strings.TrimSpace(phase) {
	case "attempt_failed", "attempt_failed_partial", "retry_layer_failed", "switching_provider":
		return true
	default:
		return false
	}
}

func appendSessionProviderFailure(sess *session.Session, trace *agent.ProviderTraceEvent) {
	if sess == nil || trace == nil {
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	existing := sessionProviderFailures(sess.Metadata)
	entry := ProviderFailurePayload{
		Timestamp:     time.Now(),
		Provider:      strings.TrimSpace(trace.Provider),
		Model:         strings.TrimSpace(trace.Model),
		Attempt:       trace.Attempt,
		MaxAttempts:   trace.MaxAttempts,
		NodeIndex:     trace.NodeIndex,
		TotalNodes:    trace.TotalNodes,
		Phase:         strings.TrimSpace(trace.Phase),
		Reason:        strings.TrimSpace(trace.Reason),
		FallbackTo:    strings.TrimSpace(trace.FallbackTo),
		FallbackModel: strings.TrimSpace(trace.FallbackModel),
	}
	existing = append(existing, entry)
	if len(existing) > storage.MaxProviderFailures {
		existing = existing[len(existing)-storage.MaxProviderFailures:]
	}
	serialized := make([]map[string]interface{}, 0, len(existing))
	for _, item := range existing {
		serialized = append(serialized, map[string]interface{}{
			"timestamp":      item.Timestamp.Format(time.RFC3339Nano),
			"provider":       item.Provider,
			"model":          item.Model,
			"attempt":        item.Attempt,
			"max_attempts":   item.MaxAttempts,
			"node_index":     item.NodeIndex,
			"total_nodes":    item.TotalNodes,
			"phase":          item.Phase,
			"reason":         item.Reason,
			"fallback_to":    item.FallbackTo,
			"fallback_model": item.FallbackModel,
		})
	}
	// Normalize to the same []interface{} shape as database reads, so the next
	// failure in this run retains earlier entries instead of silently losing them.
	bounded, err := storage.BoundProviderFailures(serialized)
	if err == nil {
		sess.Metadata[providerFailuresMetadataKey] = bounded
	}
}

func sessionFallbackStartIndex(sess *session.Session, providerRef config.ProviderType) int {
	if sess == nil || sess.Metadata == nil {
		return 0
	}
	raw, ok := sess.Metadata[fallbackProgressMetadataKey]
	if !ok || raw == nil {
		return 0
	}
	byProvider, ok := raw.(map[string]interface{})
	if !ok {
		return 0
	}
	key := config.NormalizeProviderRef(string(providerRef))
	if key == "" {
		return 0
	}
	return int(metadataNumber(byProvider, key))
}

func setSessionFallbackStartIndex(sess *session.Session, providerRef config.ProviderType, idx int) {
	if sess == nil {
		return
	}
	if idx < 0 {
		idx = 0
	}
	key := config.NormalizeProviderRef(string(providerRef))
	if key == "" {
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	current, _ := sess.Metadata[fallbackProgressMetadataKey].(map[string]interface{})
	// Session snapshots copy only the top level of Metadata, so writing into the
	// nested map in place would also move the live session to another node.
	raw := maps.Clone(current)
	if raw == nil {
		raw = map[string]interface{}{}
	}
	raw[key] = idx
	sess.Metadata[fallbackProgressMetadataKey] = raw
}

// setSessionFallbackActiveNode records which fallback chain node last served the session so the
// UI can keep showing it after the request ends. Reports whether metadata changed.
func setSessionFallbackActiveNode(sess *session.Session, trace *agent.ProviderTraceEvent) bool {
	if sess == nil || trace == nil {
		return false
	}
	provider := strings.TrimSpace(trace.Provider)
	if provider == "" {
		return false
	}
	model := strings.TrimSpace(trace.Model)
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	changed := false
	if current, _ := sess.Metadata[fallbackActiveProviderMetadataKey].(string); strings.TrimSpace(current) != provider {
		sess.Metadata[fallbackActiveProviderMetadataKey] = provider
		changed = true
	}
	if current, _ := sess.Metadata[fallbackActiveModelMetadataKey].(string); strings.TrimSpace(current) != model {
		sess.Metadata[fallbackActiveModelMetadataKey] = model
		changed = true
	}
	return changed
}

func sessionProviderFailures(metadata map[string]interface{}) []ProviderFailurePayload {
	if metadata == nil {
		return nil
	}
	raw, ok := metadata[providerFailuresMetadataKey]
	if !ok || raw == nil {
		return nil
	}
	rows, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	out := make([]ProviderFailurePayload, 0, len(rows))
	for _, row := range rows {
		rowMap, ok := row.(map[string]interface{})
		if !ok {
			continue
		}
		entry := ProviderFailurePayload{}
		if v, ok := rowMap["timestamp"].(string); ok && strings.TrimSpace(v) != "" {
			if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
				entry.Timestamp = ts
			}
		}
		if v, ok := rowMap["provider"].(string); ok {
			entry.Provider = strings.TrimSpace(v)
		}
		if v, ok := rowMap["model"].(string); ok {
			entry.Model = strings.TrimSpace(v)
		}
		entry.Attempt = int(metadataNumber(rowMap, "attempt"))
		entry.MaxAttempts = int(metadataNumber(rowMap, "max_attempts"))
		entry.NodeIndex = int(metadataNumber(rowMap, "node_index"))
		entry.TotalNodes = int(metadataNumber(rowMap, "total_nodes"))
		if v, ok := rowMap["phase"].(string); ok {
			entry.Phase = strings.TrimSpace(v)
		}
		if v, ok := rowMap["reason"].(string); ok {
			entry.Reason = strings.TrimSpace(v)
		}
		if v, ok := rowMap["fallback_to"].(string); ok {
			entry.FallbackTo = strings.TrimSpace(v)
		}
		if v, ok := rowMap["fallback_model"].(string); ok {
			entry.FallbackModel = strings.TrimSpace(v)
		}
		out = append(out, entry)
	}
	return out
}

func metadataNumber(metadata map[string]interface{}, key string) float64 {
	if metadata == nil {
		return 0
	}
	raw, ok := metadata[key]
	if !ok || raw == nil {
		return 0
	}

	switch v := raw.(type) {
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
	case uint:
		return float64(v)
	case uint64:
		return float64(v)
	case uint32:
		return float64(v)
	default:
		return 0
	}
}

func parseSessionListMetadataKeys(raw string) map[string]struct{} {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	keys := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		key := strings.TrimSpace(part)
		if key == "" {
			continue
		}
		keys[key] = struct{}{}
	}
	if len(keys) == 0 {
		return nil
	}
	return keys
}

func filterSessionListMetadata(metadata map[string]interface{}, keys map[string]struct{}) map[string]interface{} {
	if len(metadata) == 0 {
		return nil
	}
	if len(keys) == 0 {
		return metadata
	}
	filtered := make(map[string]interface{}, len(keys))
	for key := range keys {
		if value, ok := metadata[key]; ok {
			filtered[key] = value
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}
