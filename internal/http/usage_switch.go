package http

import (
	"context"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/google/uuid"
)

const usageAvailableAgainReason = "usage available again"

func chainNodeEndpoint(node config.FallbackChainNode) session.ProviderEndpoint {
	return session.ProviderEndpoint{Provider: node.Provider, Model: node.Model}
}

// recordUsageSwitch adds an already finished transition for a switch made before the
// first request. WHY: the run then starts on another model without any request or trace
// of the skipped one, so the chat showed a new model with no explanation.
// Like persistPreflightStart, it leaves detached snapshots without a run lease alone.
func (s *Server) recordUsageSwitch(ctx context.Context, sess *session.Session, source, target session.ProviderEndpoint, verdict usageVerdict) {
	if sess == nil || source == target || s.sessionManager == nil || !s.sessionManager.HoldsRunLease(ctx, sess.ID) {
		return
	}
	// A newer record would hide a transition that still has to be continued.
	if current := session.CurrentProviderTransition(sess); current != nil && !current.Terminal() {
		return
	}
	t, err := session.NewProviderTransition(uuid.NewString(), source, target, "fallback", "switch_auto")
	if err != nil {
		logging.Warn("Failed to record usage switch: %v", err)
		return
	}
	t.Phase = "completed"
	t.TargetOutcome = "selected"
	t.Reason = verdict.reason
	if verdict.skip {
		t.SourceOutcome = "skipped_usage_limit"
	}
	if verdict.until.After(time.Now()) {
		until := verdict.until.UTC()
		t.ResetsAt = &until
	}
	session.PutProviderTransition(sess, t)
}

// usageSwitchStreamEvents returns the transitions recorded since the session had known of them.
func usageSwitchStreamEvents(sess *session.Session, known int) []ChatStreamEvent {
	transitions := session.ProviderTransitions(sess)
	if known >= len(transitions) {
		return nil
	}
	events := make([]ChatStreamEvent, 0, len(transitions)-known)
	for i := known; i < len(transitions); i++ {
		events = append(events, ChatStreamEvent{Type: "provider_transition", Transition: &transitions[i], Status: string(sess.Status)})
	}
	return events
}
