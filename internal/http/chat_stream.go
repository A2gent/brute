// chat_stream.go keeps streaming chat behavior isolated from the former monolithic server.go.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strings"
	"time"
)

func (s *Server) handleChatStream(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionID")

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

	leaseCtx, release, leaseErr := s.sessionManager.AcquireRun(s.sessionRunParentContext(), sessionID)
	if leaseErr != nil || s.activeSessionRunCount(sessionID) > 0 {
		if release != nil {
			release()
		}
		s.errorResponse(w, 409, "Session already has an active run")
		return
	}
	defer release()
	sess, err := s.sessionManager.Get(sessionID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
		return
	}
	if sessionMovedToDevice(sess) {
		s.errorResponse(w, http.StatusConflict, movedSessionReason(sess))
		return
	}
	if sessionPromptEditing(sess) {
		s.errorResponse(w, 409, "Session prompt is being edited")
		return
	}
	if err := s.settlePausedTransition(sess, "closed by a new user message"); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	if t := session.CurrentProviderTransition(sess); t != nil && !t.Terminal() {
		s.errorResponse(w, 409, "Resolve the pending provider transition first")
		return
	}
	runCtx, cancelRun := s.chatStreamRunContextWithParent(r.Context(), leaseCtx, sess)
	defer cancelRun()
	removeParentTools, err := s.acquireParentAgentTools(runCtx, r, sess)
	if err != nil {
		s.errorResponse(w, http.StatusForbidden, err.Error())
		return
	}
	defer removeParentTools()
	if r.Header.Get(parentAgentToolsHeader) != "" {
		// This host turn belongs to a waiting parent, not a reconnectable UI.
		stop := context.AfterFunc(r.Context(), cancelRun)
		defer stop()
	}
	defer s.queueTelegramSessionMessageSync(sess.ID)
	defer s.closeBrowserPageIfTerminal(sess)
	if sess.Status == session.StatusQueued && sessionIsSerialQueuedAutoRun(sess) {
		s.triggerSerialSessionQueueForSession(sess)
		s.errorResponse(w, http.StatusConflict, "Session is queued for serial execution and will start automatically")
		return
	}

	lastUserMsg := ""
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if sess.Messages[i].Role == "user" {
			lastUserMsg = sess.Messages[i].Content
			break
		}
	}
	// Repeating the text of an unanswered turn is a retry; after a completed turn it is a new message.
	if sess.Status == session.StatusCompleted || lastUserMsg != req.Message || !sameMessageImages(lastUserMessageImages(sess), images) {
		sess.AddUserMessageWithImages(req.Message, images)
	}
	// A new message answers any parked question; keeping it re-showed the old
	// question when the turn ended in input_required again.
	delete(sess.Metadata, "pending_question")
	if r.Header.Get(parentAgentToolsHeader) == "" {
		if !s.reserveSessionSlot(sess) {
			s.respondChatStreamQueued(w, sess)
			return
		}
		defer s.releaseSessionSlot(sess.ID)
	}
	s.assignSessionProviderIfUnset(sess)
	sess.SetStatus(session.StatusRunning)
	if err := s.sessionManager.Save(sess); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to update session: "+err.Error())
		return
	}

	runID := s.registerActiveSessionRun(sessionID, cancelRun)
	defer func() {
		cancelRun()
		s.unregisterActiveSessionRun(sessionID, runID)
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		s.errorResponse(w, http.StatusInternalServerError, "Streaming is not supported by the server")
		return
	}

	streamWritable := true
	encoder := json.NewEncoder(w)
	stream := newChatStreamFlusher(func(event ChatStreamEvent) bool {
		s.publishSessionEvent(sessionID, event)
		if !streamWritable {
			return false
		}
		if err := encoder.Encode(event); err != nil {
			streamWritable = false
			return false
		}
		flusher.Flush()
		return true
	}, chatStreamFlushWindow, chatStreamFlushBytes)
	defer stream.Close()
	writeEvent := stream.Write

	streamConnected := writeEvent(ChatStreamEvent{Type: "status", Status: string(sess.Status)})
	var heartbeatDone chan struct{}
	if streamConnected {
		heartbeatDone = make(chan struct{})
		defer close(heartbeatDone)
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					if !writeEvent(ChatStreamEvent{Type: "heartbeat"}) {
						return
					}
				case <-heartbeatDone:
					return
				}
			}
		}()
	} else {
		logging.Warn("Chat stream disconnected before initial status event was delivered; continuing run without live streaming: session=%s", sess.ID)
	}

	if mention := s.resolveAgentMention(sess, req.Message); mention != nil {
		reply, saveErr := s.completeAgentMentionTurn(runCtx, sess, mention)
		if saveErr != nil {
			_ = writeEvent(ChatStreamEvent{Type: "error", Error: "Failed to save agent response: " + saveErr.Error(), Status: string(sess.Status), Messages: s.messagesToResponse(sess.Messages)})
			return
		}
		_ = writeEvent(ChatStreamEvent{Type: "done", Content: reply, Messages: s.messagesToResponse(sess.Messages), Status: string(sess.Status)})
		s.triggerSerialSessionQueueIfAdvanceable(sess)
		return
	}

	if s.hasDirectAgentTarget(sess) {
		chatResp, runErr := s.runDirectAgentTurn(runCtx, sess, req.Message, func(event ChatStreamEvent) {
			if event.Type != "done" && event.Type != "error" {
				_ = writeEvent(event)
			}
		})
		if runErr != nil && isCancellationError(runErr) {
			s.persistInterruptedDirectAgentTurn(sess, chatResp, true)
			sess.SetStatus(session.StatusPaused)
			_ = s.sessionManager.Save(sess)
			_ = writeEvent(ChatStreamEvent{Type: "error", Error: "Request was canceled before completion.", Status: string(sess.Status), Messages: s.messagesToResponse(sess.Messages)})
			return
		}
		if runErr != nil {
			s.persistInterruptedDirectAgentTurn(sess, chatResp, false)
			addDirectAgentFailedAssistantMessage(sess, runErr)
			sess.SetStatus(session.StatusFailed)
			_ = s.sessionManager.Save(sess)
			s.refreshSessionSummaryAsync(sess)
			s.triggerSerialSessionQueueIfAdvanceable(sess)
			_ = writeEvent(ChatStreamEvent{Type: "error", Error: "Agent error: " + runErr.Error(), Status: string(sess.Status), Messages: s.messagesToResponse(sess.Messages)})
			return
		}
		appendDirectAgentReply(sess, chatResp)
		sess.SetStatus(session.StatusCompleted)
		if chatResp.Status == string(session.StatusInputRequired) || chatResp.Status == string(session.StatusPaused) || chatResp.Status == string(session.StatusWaitingExternal) {
			sess.SetStatus(session.Status(chatResp.Status))
		}
		if saveErr := s.sessionManager.Save(sess); saveErr != nil {
			_ = writeEvent(ChatStreamEvent{Type: "error", Error: "Failed to save agent response: " + saveErr.Error(), Status: string(sess.Status), Messages: s.messagesToResponse(sess.Messages)})
			return
		}
		s.refreshSessionSummaryAsync(sess)
		if event := s.inputRequiredStreamEvent(sess); event != nil {
			_ = writeEvent(*event)
		}
		_ = writeEvent(ChatStreamEvent{Type: "done", Content: chatResp.Content, Messages: s.messagesToResponse(sess.Messages), Status: string(sess.Status), Usage: &chatResp.Usage})
		s.triggerSerialSessionQueueIfAdvanceable(sess)
		return
	}

	providerType := s.resolveSessionProviderType(sess)
	model := s.resolveSessionModel(sess, providerType)
	routingPrompt := messageForRouting(req.Message, len(images))
	knownTransitions := len(session.ProviderTransitions(sess))
	target, err := s.resolveExecutionTarget(runCtx, providerType, model, routingPrompt, sess)
	for _, event := range usageSwitchStreamEvents(sess, knownTransitions) {
		_ = writeEvent(event)
	}
	if err != nil {
		sess.AddAssistantMessage(fmt.Sprintf("Unable to start request: %s", err.Error()), nil)
		sess.SetStatus(session.StatusFailed)
		s.sessionManager.Save(sess)
		s.triggerSerialSessionQueueIfAdvanceable(sess)
		_ = writeEvent(ChatStreamEvent{
			Type:     "error",
			Error:    "Provider configuration error: " + err.Error(),
			Status:   string(sess.Status),
			Messages: s.messagesToResponse(sess.Messages),
		})
		return
	}
	if setSessionRoutedProviderAndModel(sess, providerType, target.ProviderType, target.Model, target.RoutingRule, target.RoutingReason) {
		if err := s.sessionManager.Save(sess); err != nil {
			logging.Warn("Failed to persist session routed target metadata: %v", err)
		}
	}
	if event := routerDecisionStreamEvent(providerType, target); event != nil {
		_ = writeEvent(*event)
	}

	systemPrompt, err := s.buildSystemPromptForSession(sess)
	if err != nil {
		sess.SetStatus(session.StatusFailed)
		_ = s.sessionManager.Save(sess)
		s.triggerSerialSessionQueueIfAdvanceable(sess)
		_ = writeEvent(ChatStreamEvent{Type: "error", Error: err.Error(), Status: string(sess.Status)})
		return
	}
	agentConfig := s.withSessionPromptTools(s.agentConfigFromTarget(sess, target, systemPrompt, s.config.MaxSteps, s.config.Temperature))
	ag := s.newAgentFromConfig(agentConfig, target.Client, s.toolManagerForSession(sess))

	content, usage, err := ag.RunWithEvents(runCtx, sess, req.Message, func(ev agent.Event) {
		if event, ok := s.agentEventToStreamEvent(sess, target.ProviderType, ev); ok {
			_ = writeEvent(event)
		}
	})

	if err != nil {
		if errors.Is(err, agent.ErrTransitionPaused) {
			_ = writeEvent(ChatStreamEvent{Type: "provider_transition", Transition: session.CurrentProviderTransition(sess), Status: string(sess.Status), Error: err.Error()})
			return
		}
		if errors.Is(err, agent.ErrLowDiskSpace) {
			_ = writeEvent(ChatStreamEvent{Type: "error", Error: err.Error(), Status: string(sess.Status), Messages: s.messagesToResponse(sess.Messages)})
			return
		}
		// A parent proxying this run (direct agent) counts tokens only from the
		// stream, so a stopped or failed turn must still report what it spent.
		spent := usageResponseFromLLM(usage)
		if isCancellationError(err) {
			sess.SetStatus(session.StatusPaused)
			s.sessionManager.Save(sess)
			_ = writeEvent(ChatStreamEvent{
				Type:     "error",
				Error:    "Request was canceled before completion.",
				Status:   string(sess.Status),
				Messages: s.messagesToResponse(sess.Messages),
				Usage:    &spent,
			})
			return
		}
		adaptedErr := s.adaptProviderErrorMessage(target.ProviderType, err)
		addRequestFailedAssistantMessage(sess, adaptedErr)
		sess.SetStatus(session.StatusFailed)
		s.sessionManager.Save(sess)
		s.triggerSerialSessionQueueIfAdvanceable(sess)
		_ = writeEvent(ChatStreamEvent{
			Type:     "error",
			Error:    "Agent error: " + adaptedErr.Error(),
			Status:   string(sess.Status),
			Messages: s.messagesToResponse(sess.Messages),
			Usage:    &spent,
		})
		return
	}

	if event := s.inputRequiredStreamEvent(sess); event != nil {
		_ = writeEvent(*event)
	}

	// The LLM summary pass runs in the background so `done` and queue
	// advancement are not delayed by an extra provider round-trip.
	s.refreshSessionSummaryAsync(sess)
	doneUsage := usageResponseFromLLM(usage)
	_ = writeEvent(ChatStreamEvent{
		Type:     "done",
		Content:  content,
		Messages: s.messagesToResponse(sess.Messages),
		Status:   string(sess.Status),
		Usage:    &doneUsage,
	})
	s.triggerSerialSessionQueueIfAdvanceable(sess)
}

func (s *Server) inputRequiredStreamEvent(sess *session.Session) *ChatStreamEvent {
	if s == nil || sess == nil || sess.Status != session.StatusInputRequired {
		return nil
	}

	var pending *session.QuestionData
	if s.sessionManager != nil {
		if question, err := s.sessionManager.GetPendingQuestion(sess.ID); err == nil {
			pending = question
		}
	}

	return &ChatStreamEvent{
		Type:     "input_required",
		Status:   string(sess.Status),
		Messages: s.messagesToResponse(sess.Messages),
		Question: pending,
	}
}

func streamLastMessageResponse(s *Server, sess *session.Session) *MessageResponse {
	if sess == nil || len(sess.Messages) == 0 {
		return nil
	}
	msg := s.messageToResponse(sess.Messages[len(sess.Messages)-1])
	return &msg
}
