package http

import (
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

// mirrorDirectAgentUsage shows the child's in-flight usage on the parent.
// WHY: the parent only gets final totals when the child's turn ends, so its list
// row stayed at 0 tokens for hours. usage is cumulative for the turn and is
// replaced by addDirectAgentUsage once the turn is saved.
func (s *Server) mirrorDirectAgentUsage(sess *session.Session, usage *UsageResponse) {
	if usage == nil {
		return
	}
	input := max(usage.InputTokens, 0)
	cached := min(max(usage.CachedInputTokens, 0), input)
	patch := map[string]interface{}{
		"provisional_input_tokens":        float64(input - cached),
		"provisional_output_tokens":       float64(max(usage.OutputTokens, 0)),
		"provisional_cached_input_tokens": float64(cached),
		"provisional_billed_input_tokens": float64(input),
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	changed := false
	for key, value := range patch {
		changed = changed || sess.Metadata[key] != value
		sess.Metadata[key] = value
	}
	if !changed {
		return
	}
	if err := s.sessionManager.SaveMetadataKeys(sess.ID, patch); err != nil {
		logging.Warn("Direct agent: failed to save live usage of %s: %v", sess.ID, err)
	}
}

func clearDirectAgentLiveUsage(sess *session.Session) {
	for _, key := range []string{"provisional_input_tokens", "provisional_output_tokens", "provisional_cached_input_tokens", "provisional_billed_input_tokens"} {
		delete(sess.Metadata, key)
	}
}
