package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/go-chi/chi/v5"
)

// Queued messages are delivered by the server, not the browser: they live in their
// own table, and the last active run ending (unregisterActiveSessionRun) promotes the
// oldest one into a new run. Closing the UI therefore never strands them.

func (s *Server) pendingMessagesResponse(sessionID string) []PendingMessageResponse {
	out := []PendingMessageResponse{}
	pending, err := s.sessionManager.ListPendingMessages(sessionID)
	if err != nil {
		logging.Warn("Failed to list queued messages: session=%s error=%v", sessionID, err)
		return out
	}
	for _, msg := range pending {
		item := PendingMessageResponse{ID: msg.ID, Content: msg.Content, CreatedAt: msg.CreatedAt.Format(time.RFC3339)}
		for _, img := range msg.Images {
			item.Images = append(item.Images, MessageImagePayload{
				Path: img.Path, SHA256: img.SHA256, Width: img.Width, Height: img.Height,
				Name: img.Name, MediaType: img.MediaType, DataBase64: img.DataBase64, URL: img.URL,
			})
		}
		out = append(out, item)
	}
	return out
}

func (s *Server) publishPendingMessages(sessionID string) []PendingMessageResponse {
	pending := s.pendingMessagesResponse(sessionID)
	s.publishSessionEvent(sessionID, ChatStreamEvent{Type: "queue_updated", PendingMessages: pending})
	return pending
}

func (s *Server) handleListPendingMessages(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionID")
	if _, err := s.sessionManager.Get(sessionID); err != nil {
		if s.proxyDockerDelegatedSubresource(w, r, sessionID, "/queue") {
			return
		}
		s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]interface{}{"messages": s.pendingMessagesResponse(sessionID)})
}

func (s *Server) handleQueuePendingMessage(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionID")
	if _, err := s.sessionManager.Get(sessionID); err != nil {
		if s.proxyDockerDelegatedSubresource(w, r, sessionID, "/queue") {
			return
		}
	}

	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	images, err := normalizeIncomingImages(req.Images)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid images payload: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Message) == "" && len(images) == 0 {
		s.errorResponse(w, http.StatusBadRequest, "Message or images are required")
		return
	}

	blockReason, err := s.writeUnlessMoved(sessionID, func() error {
		_, err := s.sessionManager.QueuePendingMessage(sessionID, req.Message, images)
		return err
	})
	if blockReason != "" {
		s.errorResponse(w, http.StatusConflict, blockReason)
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Failed to queue message: "+err.Error())
		return
	}
	logging.LogSession("message_queued", sessionID, "via HTTP")
	pending := s.publishPendingMessages(sessionID)
	// If the run already ended between the client's check and now, don't strand it.
	go s.drainSessionPendingMessages(sessionID)
	s.jsonResponse(w, http.StatusOK, map[string]interface{}{"status": "ok", "messages": pending})
}

func (s *Server) handleUpdatePendingMessage(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionID")
	messageID := chi.URLParam(r, "messageID")
	if _, err := s.sessionManager.Get(sessionID); err != nil {
		if s.proxyDockerDelegatedSubresource(w, r, sessionID, "/queue/"+messageID) {
			return
		}
		s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
		return
	}

	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	if strings.TrimSpace(req.Message) == "" {
		hasImages := false
		if list, err := s.sessionManager.ListPendingMessages(sessionID); err == nil {
			for _, msg := range list {
				if msg.ID == messageID && len(msg.Images) > 0 {
					hasImages = true
					break
				}
			}
		}
		if !hasImages {
			s.errorResponse(w, http.StatusBadRequest, "Message cannot be empty")
			return
		}
	}

	updated, err := s.sessionManager.UpdatePendingMessage(sessionID, messageID, req.Message)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to update queued message: "+err.Error())
		return
	}
	if !updated {
		s.errorResponse(w, http.StatusNotFound, "Queued message not found (it may have already been delivered)")
		return
	}
	pending := s.publishPendingMessages(sessionID)
	s.jsonResponse(w, http.StatusOK, map[string]interface{}{"status": "ok", "messages": pending})
}

func (s *Server) handleDeletePendingMessage(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionID")
	messageID := chi.URLParam(r, "messageID")
	if _, err := s.sessionManager.Get(sessionID); err != nil {
		if s.proxyDockerDelegatedSubresource(w, r, sessionID, "/queue/"+messageID) {
			return
		}
		s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
		return
	}

	if _, err := s.sessionManager.TakePendingMessage(sessionID, messageID); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to delete queued message: "+err.Error())
		return
	}
	pending := s.publishPendingMessages(sessionID)
	s.jsonResponse(w, http.StatusOK, map[string]interface{}{"status": "ok", "messages": pending})
}

// handleSteerPendingMessage promotes a queued message into the active run. The agent
// loop reads injected notes before building its next LLM request, so the message takes
// effect after the in-flight model call/tool batch instead of waiting for the run to end.
// If the run already ended, it simply starts a new run with the message. A session that
// still waits for its turn keeps waiting, with the message added to its request.
func (s *Server) handleSteerPendingMessage(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionID")
	messageID := chi.URLParam(r, "messageID")
	sess, err := s.sessionManager.Get(sessionID)
	if err != nil {
		if s.proxyDockerDelegatedSubresource(w, r, sessionID, "/queue/"+messageID+"/steer") {
			return
		}
		s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
		return
	}

	leaseCtx, release, idle := s.awaitIdleRunLease(sessionID, steerLeaseTimeout)
	if !idle && s.activeSessionRunCount(sessionID) == 0 {
		s.errorResponse(w, http.StatusConflict, "Session is busy, the message stays in the queue")
		return
	}
	msg, err := s.sessionManager.TakePendingMessage(sessionID, messageID)
	if err != nil || msg == nil {
		if idle {
			release()
		}
		if err != nil {
			s.errorResponse(w, http.StatusInternalServerError, "Failed to steer queued message: "+err.Error())
			return
		}
		s.errorResponse(w, http.StatusNotFound, "Queued message not found (it may have already been delivered)")
		return
	}

	if idle {
		err = s.deliverToIdleSession(leaseCtx, release, sessionID, msg)
	} else {
		err = s.steerIntoActiveRun(sess, msg)
	}
	if err != nil {
		s.requeuePendingMessage(sessionID, msg)
		// The run may have ended while the message was out of the queue.
		go s.drainSessionPendingMessages(sessionID)
		s.errorResponse(w, http.StatusConflict, "Message stays in the queue: "+err.Error())
		return
	}
	pending := s.publishPendingMessages(sessionID)
	s.jsonResponse(w, http.StatusOK, map[string]interface{}{"status": "ok", "messages": pending})
}

const (
	steerLeaseTimeout    = 3 * time.Second
	drainLeaseTimeout    = 30 * time.Second
	pendingLeaseInterval = 25 * time.Millisecond
)

// awaitIdleRunLease takes the run lease of a session without an active run. A finished
// run unregisters before its deferred cleanup releases the lease, so a single attempt
// would fail right when the queue has to be delivered. It gives up once a run is active.
func (s *Server) awaitIdleRunLease(sessionID string, timeout time.Duration) (context.Context, func(), bool) {
	deadline := time.Now().Add(timeout)
	for s.activeSessionRunCount(sessionID) == 0 {
		leaseCtx, release, err := s.sessionManager.AcquireRun(s.sessionRunParentContext(), sessionID)
		if err == nil {
			return leaseCtx, release, true
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(pendingLeaseInterval)
	}
	return nil, nil, false
}

func (s *Server) requeuePendingMessage(sessionID string, msg *session.PendingMessage) {
	if _, err := s.sessionManager.QueuePendingMessage(sessionID, msg.Content, msg.Images); err != nil {
		logging.Error("Failed to return message to the queue: session=%s error=%v", sessionID, err)
	}
	s.publishPendingMessages(sessionID)
}

func (s *Server) steerIntoActiveRun(sess *session.Session, msg *session.PendingMessage) error {
	// The child agent is the one that reads the note: without it the text would only
	// show up in the parent transcript.
	direct := s.steersDirectAgent(sess)
	if direct {
		if err := s.forwardDirectAgentInjection(s.sessionRunParentContext(), sess, msg.Content, msg.Images); err != nil {
			return err
		}
	}
	// Under the lock a run that ends right now cannot check for unanswered notes
	// between the active-run check and the insert.
	s.pendingDrainMu.Lock()
	defer s.pendingDrainMu.Unlock()
	if s.activeSessionRunCount(sess.ID) == 0 && !direct {
		return errors.New("the run has just ended")
	}
	fresh, err := s.sessionManager.InjectUserMessage(sess.ID, msg.Content, msg.Images)
	if err != nil {
		if direct {
			// The child already has it, so returning it to the queue would run it twice.
			logging.Error("Steered message reached the agent but not the parent transcript: session=%s error=%v", sess.ID, err)
			return nil
		}
		return err
	}
	logging.LogSession("message_steered", sess.ID, "queued message promoted into active run")
	s.publishSessionEvent(sess.ID, s.sessionSnapshotStreamEvent(fresh))
	s.queueTelegramSessionMessageSync(sess.ID)
	return nil
}

// deliverToIdleSession owns the lease: it either hands it to the started run or releases it.
func (s *Server) deliverToIdleSession(leaseCtx context.Context, release func(), sessionID string, msg *session.PendingMessage) error {
	sess, err := s.sessionManager.Get(sessionID)
	if err == nil {
		err = pendingDeliveryBlocked(sess)
	}
	if err != nil {
		release()
		return err
	}
	if sess.Status == session.StatusQueued {
		defer release()
		return s.extendQueuedPrompt(sess, msg)
	}
	sess.AddUserMessageWithImages(msg.Content, msg.Images)
	return s.startPendingRun(leaseCtx, release, sess, msg.Content)
}

func pendingDeliveryBlocked(sess *session.Session) error {
	if sessionMovedToDevice(sess) {
		return errors.New(movedSessionReason(sess))
	}
	if sessionPromptEditing(sess) {
		return errors.New("the session prompt is being edited")
	}
	if t := session.CurrentProviderTransition(sess); t != nil && !t.Terminal() {
		return errors.New("resolve the pending provider transition first")
	}
	return nil
}

// extendQueuedPrompt joins the text to the waiting request because the queue worker
// hands a single prompt to the agent; starting here would bypass the project queue.
func (s *Server) extendQueuedPrompt(sess *session.Session, msg *session.PendingMessage) error {
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		prompt := &sess.Messages[i]
		if prompt.Role != "user" {
			continue
		}
		prompt.Content = strings.TrimSpace(prompt.Content + "\n\n" + msg.Content)
		prompt.Images = append(prompt.Images, msg.Images...)
		sess.MarkMessageChanged(prompt.ID)
		if err := s.sessionManager.Save(sess); err != nil {
			return err
		}
		s.publishSessionEvent(sess.ID, s.sessionSnapshotStreamEvent(sess))
		return nil
	}
	return errors.New("the queued session has no request yet")
}

// unansweredInjectedNote finds a note that landed after the run's last look at the transcript.
func unansweredInjectedNote(sess *session.Session) *session.Message {
	last := sess.GetLastMessage()
	if last == nil || last.Role != "user" || !injectedDuringRun(last.Metadata) {
		return nil
	}
	return last
}

func (s *Server) hasPendingWork(sessionID string) bool {
	s.pendingDrainMu.Lock()
	defer s.pendingDrainMu.Unlock()
	if s.activeSessionRunCount(sessionID) > 0 {
		return false
	}
	sess, err := s.sessionManager.Get(sessionID)
	if err != nil || sess.Status != session.StatusCompleted {
		return false
	}
	if unansweredInjectedNote(sess) != nil {
		return true
	}
	pending, err := s.sessionManager.ListPendingMessages(sessionID)
	return err == nil && len(pending) > 0
}

// drainSessionPendingMessages starts a run for the oldest queued message when the
// session is idle after a normal completion. Failed, paused (user stop) and
// input-required sessions keep their queue so nothing runs behind the user's back.
func (s *Server) drainSessionPendingMessages(sessionID string) {
	if s == nil || s.sessionManager == nil || sessionID == "" || !s.hasPendingWork(sessionID) {
		return
	}
	leaseCtx, release, ok := s.awaitIdleRunLease(sessionID, drainLeaseTimeout)
	if !ok {
		if s.activeSessionRunCount(sessionID) == 0 {
			logging.Warn("Queued messages not delivered, session stayed busy: session=%s", sessionID)
		}
		return
	}
	sess, err := s.sessionManager.Get(sessionID)
	if err != nil || sess.Status != session.StatusCompleted || pendingDeliveryBlocked(sess) != nil {
		release()
		return
	}
	if note := unansweredInjectedNote(sess); note != nil {
		// From here on it is an ordinary request, not a side note of the finished run.
		delete(note.Metadata, "injected_during_run")
		sess.MarkMessageChanged(note.ID)
		if err := s.startPendingRun(leaseCtx, release, sess, note.Content); err != nil {
			logging.Warn("Failed to answer injected message: session=%s error=%v", sessionID, err)
		}
		return
	}
	msg, err := s.sessionManager.TakeNextPendingMessage(sessionID)
	if err != nil || msg == nil {
		release()
		return
	}
	if err := s.deliverToIdleSession(leaseCtx, release, sessionID, msg); err != nil {
		logging.Warn("Failed to start queued message run: session=%s error=%v", sessionID, err)
		s.requeuePendingMessage(sessionID, msg)
		return
	}
	s.publishPendingMessages(sessionID)
}

// startPendingRun starts a background run for a session whose last user turn is already
// appended. It owns the lease and releases it on failure or when the run ends.
func (s *Server) startPendingRun(leaseCtx context.Context, release func(), sess *session.Session, prompt string) error {
	s.assignSessionProviderIfUnset(sess)
	sess.SetStatus(session.StatusRunning)
	if err := s.sessionManager.Save(sess); err != nil {
		release()
		return err
	}
	runCtx, cancelRun := context.WithCancel(leaseCtx)
	runID := s.registerActiveSessionRun(sess.ID, cancelRun)
	s.publishSessionEvent(sess.ID, s.sessionSnapshotStreamEvent(sess))
	logging.LogSession("queued_message_started", sess.ID, "queued message promoted to a new run")

	go func() {
		defer release()
		defer s.queueTelegramSessionMessageSync(sess.ID)
		defer func() {
			cancelRun()
			s.unregisterActiveSessionRun(sess.ID, runID)
		}()
		result, runErr := s.runSessionWithoutStreaming(runCtx, sess, prompt)
		if finalizeErr := s.finalizeSessionRunWithoutStreaming(runCtx, sess, result, runErr); finalizeErr != nil {
			logging.Warn("Queued message run failed: session=%s error=%v", sess.ID, finalizeErr)
		}
	}()
	return nil
}
