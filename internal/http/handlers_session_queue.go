package http

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

type QueueSessionsRequest struct {
	SessionIDs []string `json:"session_ids"`
}

type QueueSessionsMutationResponse struct {
	Updated []string `json:"updated"`
	Skipped []string `json:"skipped"`
}

func (s *Server) handlePauseQueuedSessions(w http.ResponseWriter, r *http.Request) {
	s.mutateQueuedSessions(w, r, true)
}

func (s *Server) handleResumeQueuedSessions(w http.ResponseWriter, r *http.Request) {
	s.mutateQueuedSessions(w, r, false)
}

func (s *Server) handleStartQueuedSessions(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.decodeQueueSessionIDs(w, r)
	if !ok {
		return
	}

	resp := QueueSessionsMutationResponse{
		Updated: make([]string, 0, len(ids)),
		Skipped: make([]string, 0),
	}
	for _, id := range ids {
		if _, _, errMessage := s.startQueuedSession(id); errMessage != "" {
			resp.Skipped = append(resp.Skipped, id)
			continue
		}
		resp.Updated = append(resp.Updated, id)
	}
	s.jsonResponse(w, http.StatusOK, resp)
}

const continueSessionPrompt = "Continue"

func (s *Server) handleContinueSessions(w http.ResponseWriter, r *http.Request) {
	s.resumeStoppedSessions(w, r, s.queueSessionForAdmission)
}

func (s *Server) handleRequeueSessions(w http.ResponseWriter, r *http.Request) {
	s.resumeStoppedSessions(w, r, s.queueSessionInProject)
}

func (s *Server) resumeStoppedSessions(w http.ResponseWriter, r *http.Request, enqueue func(*session.Session) error) {
	ids, ok := s.decodeQueueSessionIDs(w, r)
	if !ok {
		return
	}

	resp := QueueSessionsMutationResponse{
		Updated: make([]string, 0, len(ids)),
		Skipped: make([]string, 0),
	}
	for _, id := range ids {
		if !s.resumeStoppedSession(id, sessionIsStopped, enqueue) {
			resp.Skipped = append(resp.Skipped, id)
			continue
		}
		resp.Updated = append(resp.Updated, id)
	}
	s.jsonResponse(w, http.StatusOK, resp)
}

func sessionIsStopped(sess *session.Session) bool {
	switch sess.Status {
	case session.StatusPaused, session.StatusFailed, session.StatusCompleted:
		return true
	default:
		return false
	}
}

// queueSessionInProject returns a session to its project's queue, unlike the admission
// queue, which starts it as soon as the global limits allow.
func (s *Server) queueSessionInProject(sess *session.Session) error {
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	sess.Metadata[sessionQueueModeMetadataKey] = sessionQueueModeSerial
	sess.Metadata[sessionQueueAutoStartKey] = true
	delete(sess.Metadata, sessionAwaitsAdmissionKey)
	setSessionQueuePaused(sess, false)
	sess.SetStatus(session.StatusQueued)
	if err := s.sessionManager.Save(sess); err != nil {
		return err
	}
	s.triggerSerialSessionQueueForSession(sess)
	return nil
}

// resumeStoppedSession always goes through a queue, so a bulk action never starts
// more sessions than the concurrency limits allow.
func (s *Server) resumeStoppedSession(id string, eligible func(*session.Session) bool, enqueue func(*session.Session) error) bool {
	_, release, err := s.sessionManager.AcquireRun(s.sessionRunParentContext(), id)
	if err != nil {
		return false
	}
	defer release()

	sess, err := s.sessionManager.Get(id)
	if err != nil || s.sessionIsBusy(sess) || sessionArchivedAt(sess) != nil || !eligible(sess) {
		return false
	}
	if err := s.settlePausedTransition(sess, "closed by a new user message"); err != nil {
		logging.Warn("Failed to continue session %s: %v", id, err)
		return false
	}
	if pendingDeliveryBlocked(sess) != nil {
		return false
	}

	// Same retry rule as the chat: an unanswered "Continue" is not repeated.
	if last, _ := lastUserMessage(sess); sess.Status == session.StatusCompleted || last != continueSessionPrompt {
		sess.AddUserMessage(continueSessionPrompt)
	}
	delete(sess.Metadata, "pending_question")
	if err := enqueue(sess); err != nil {
		logging.Warn("Failed to continue session %s: %v", id, err)
		return false
	}
	return true
}

func (s *Server) handleDismissQueuedSessions(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.decodeQueueSessionIDs(w, r)
	if !ok {
		return
	}

	resp := QueueSessionsMutationResponse{
		Updated: make([]string, 0, len(ids)),
		Skipped: make([]string, 0),
	}
	now := time.Now()
	for _, id := range ids {
		if !s.dismissNeverStartedQueuedSession(r.Context(), id, now) {
			resp.Skipped = append(resp.Skipped, id)
			continue
		}
		resp.Updated = append(resp.Updated, id)
	}
	s.jsonResponse(w, http.StatusOK, resp)
}

func (s *Server) dismissNeverStartedQueuedSession(ctx context.Context, id string, now time.Time) bool {
	_, release, leaseErr := s.sessionManager.AcquireRun(ctx, id)
	if leaseErr != nil {
		return false
	}
	defer release()
	return s.dismissLeasedQueuedSession(id, now, nil)
}

// dismissLeasedQueuedSession expects the caller to hold the session's run lease.
func (s *Server) dismissLeasedQueuedSession(id string, now time.Time, metadata map[string]interface{}) bool {
	sess, err := s.sessionManager.Get(id)
	if err != nil {
		return false
	}
	if s.sessionIsBusy(sess) || sess.Status != session.StatusQueued || sess.HasAssistantMessage() {
		return false
	}
	if sessionArchivedAt(sess) == nil {
		sess.Metadata = storage.SetSessionMetadataTime(sess.Metadata, storage.SessionArchivedAtKey, &now)
	}
	for key, value := range metadata {
		sess.Metadata[key] = value
	}
	sess.SetStatus(session.StatusDismissed)
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to dismiss queued session %s: %v", id, err)
		return false
	}
	return true
}

func (s *Server) decodeQueueSessionIDs(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	var req QueueSessionsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return nil, false
	}

	ids := make([]string, 0, len(req.SessionIDs))
	seen := make(map[string]struct{}, len(req.SessionIDs))
	for _, rawID := range req.SessionIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		s.errorResponse(w, http.StatusBadRequest, "session_ids is required")
		return nil, false
	}
	return ids, true
}

func (s *Server) mutateQueuedSessions(w http.ResponseWriter, r *http.Request, pause bool) {
	ids, ok := s.decodeQueueSessionIDs(w, r)
	if !ok {
		return
	}

	resp := QueueSessionsMutationResponse{
		Updated: make([]string, 0, len(ids)),
		Skipped: make([]string, 0),
	}
	scopesToResume := make(map[string]struct{})

	for _, id := range ids {
		if s.mutateQueuedSession(r.Context(), id, pause, scopesToResume) {
			resp.Updated = append(resp.Updated, id)
		} else {
			resp.Skipped = append(resp.Skipped, id)
		}
	}

	if !pause {
		for scope := range scopesToResume {
			s.triggerSerialSessionQueue(scope)
		}
	}

	s.jsonResponse(w, http.StatusOK, resp)
}

func (s *Server) mutateQueuedSession(ctx context.Context, id string, pause bool, scopesToResume map[string]struct{}) bool {
	// Without the lease a stale save here could revive a session that is starting or moving to another device.
	_, release, err := s.sessionManager.AcquireRun(ctx, id)
	if err != nil {
		return false
	}
	defer release()
	sess, err := s.sessionManager.Get(id)
	if err != nil {
		return false
	}
	if sess.Status != session.StatusQueued {
		return false
	}
	if pause {
		if sessionIsQueuePaused(sess) {
			return false
		}
		setSessionQueuePaused(sess, true)
	} else {
		if _, hasMode := sess.Metadata[sessionQueueModeMetadataKey]; !hasMode && !sessionAwaitsAdmission(sess) {
			if sess.Metadata == nil {
				sess.Metadata = make(map[string]interface{})
			}
			sess.Metadata[sessionQueueModeMetadataKey] = sessionQueueModeSerial
			sess.Metadata[sessionQueueAutoStartKey] = true
		} else if !sessionIsQueuePaused(sess) {
			return false
		}
		setSessionQueuePaused(sess, false)
		if sessionIsSerialQueuedAutoRun(sess) {
			scopesToResume[serialQueueScopeForSession(sess)] = struct{}{}
		}
	}
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to update queue pause state for session %s: %v", id, err)
		return false
	}
	return true
}
