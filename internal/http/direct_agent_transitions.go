package http

import (
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

// mirrorDirectAgentTransition stores a provider switch of the child on the parent.
// WHY: the child runs the fallback chain, but the user reads the parent, which showed
// only the last provider error. The child's record is anchored to child message IDs the
// parent does not have, so the copy gets its own anchor and the event carries the copy.
func (s *Server) mirrorDirectAgentTransition(sess *session.Session, event ChatStreamEvent) ChatStreamEvent {
	if event.Transition == nil || event.Transition.Cause != "fallback" {
		return event
	}
	mirrored := *event.Transition
	for _, known := range session.ProviderTransitions(sess) {
		if known.ID == mirrored.ID && known.Revision > mirrored.Revision {
			event.Transition = &known
			return event
		}
	}
	mirrored.Timeline = nil
	session.PutProviderTransition(sess, &mirrored)
	s.saveMirroredTransitions(sess)
	event.Transition = &mirrored
	return event
}

// settleDirectAgentTransition closes a copy whose final state never arrived because the
// child stream broke or was stopped. WHY: an unfinished record rejects every next message.
func (s *Server) settleDirectAgentTransition(sess *session.Session, runErr error) *session.ProviderTransition {
	t := session.CurrentProviderTransition(sess)
	if t == nil || t.Cause != "fallback" || t.Terminal() || t.Phase == "paused" {
		return nil
	}
	t.Phase = "completed"
	if runErr != nil {
		t.Phase, t.TargetOutcome, t.Error = "paused", "failed", "continuation interrupted: "+runErr.Error()
	}
	session.PutProviderTransition(sess, t)
	s.saveMirroredTransitions(sess)
	return t
}

func (s *Server) saveMirroredTransitions(sess *session.Session) {
	patch := map[string]interface{}{session.TransitionMetadataKey: sess.Metadata[session.TransitionMetadataKey]}
	if err := s.sessionManager.SaveMetadataKeys(sess.ID, patch); err != nil {
		logging.Warn("Direct agent: failed to save provider transitions of %s: %v", sess.ID, err)
	}
}
