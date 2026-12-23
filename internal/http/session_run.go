package http

import (
	"context"
	"errors"
	"fmt"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

var errSessionProviderConfiguration = errors.New("session provider configuration")

type sessionRunResult struct {
	Content      string
	Usage        llm.TokenUsage
	DirectAgent  bool
	DirectReply  ChatResponse
	Status       string
	ProviderType config.ProviderType
}

type sessionProviderConfigError struct {
	err error
}

func (e *sessionProviderConfigError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *sessionProviderConfigError) Unwrap() error {
	return errSessionProviderConfiguration
}

func (s *Server) runSessionWithoutStreaming(ctx context.Context, sess *session.Session, userMessage string) (sessionRunResult, error) {
	ctx, release, leaseErr := s.sessionManager.AcquireRun(ctx, sess.ID)
	if leaseErr != nil {
		return sessionRunResult{}, leaseErr
	}
	defer release()
	result := sessionRunResult{}
	stream := newChatStreamFlusher(func(event ChatStreamEvent) bool {
		s.publishSessionEvent(sess.ID, event)
		return true
	}, chatStreamFlushWindow, chatStreamFlushBytes)
	defer stream.Close()
	publishEvent := func(event ChatStreamEvent) { stream.Write(event) }
	if s.hasDirectAgentTarget(sess) {
		result.DirectAgent = true
		// The child's done/error carry the child's transcript; the parent publishes
		// its own terminal event below (same filter as the streaming chat path).
		chatResp, err := s.runDirectAgentTurn(ctx, sess, userMessage, func(event ChatStreamEvent) {
			if event.Type != "done" && event.Type != "error" {
				publishEvent(event)
			}
		})
		result.Content = chatResp.Content
		result.DirectReply = chatResp
		result.Usage = llm.TokenUsage{InputTokens: chatResp.Usage.InputTokens, OutputTokens: chatResp.Usage.OutputTokens}
		result.Status = chatResp.Status
		return result, err
	}

	if s.assignSessionProviderIfUnset(sess) {
		if err := s.sessionManager.Save(sess); err != nil {
			logging.Warn("Failed to persist session provider metadata: %v", err)
		}
	}
	providerType := s.resolveSessionProviderType(sess)
	model := s.resolveSessionModel(sess, providerType)
	result.ProviderType = providerType
	routingPrompt := messageForRouting(userMessage, len(lastUserMessageImages(sess)))
	knownTransitions := len(session.ProviderTransitions(sess))
	target, err := s.resolveExecutionTarget(ctx, providerType, model, routingPrompt, sess)
	for _, event := range usageSwitchStreamEvents(sess, knownTransitions) {
		publishEvent(event)
	}
	if err != nil {
		return result, &sessionProviderConfigError{err: err}
	}
	result.ProviderType = target.ProviderType
	if setSessionRoutedProviderAndModel(sess, providerType, target.ProviderType, target.Model, target.RoutingRule, target.RoutingReason) {
		if err := s.sessionManager.Save(sess); err != nil {
			logging.Warn("Failed to persist session routed target metadata: %v", err)
		}
	}
	if event := routerDecisionStreamEvent(providerType, target); event != nil {
		publishEvent(*event)
	}

	systemPrompt, err := s.buildSystemPromptForSession(sess)
	if err != nil {
		return result, err
	}
	agentConfig := s.withSessionPromptTools(s.agentConfigFromTarget(sess, target, systemPrompt, s.config.MaxSteps, s.config.Temperature))

	ag := s.newAgentFromConfig(agentConfig, target.Client, s.toolManagerForSession(sess))
	content, usage, err := ag.RunWithEvents(ctx, sess, userMessage, func(ev agent.Event) {
		if event, ok := s.agentEventToStreamEvent(sess, target.ProviderType, ev); ok {
			publishEvent(event)
		}
	})
	result.Content = content
	result.Usage = usage
	return result, err
}

func (s *Server) finalizeSessionRunWithoutStreaming(ctx context.Context, sess *session.Session, result sessionRunResult, runErr error) error {
	defer s.closeBrowserPageIfTerminal(sess)
	publishError := func(message string) {
		s.publishSessionEvent(sess.ID, ChatStreamEvent{
			Type:     "error",
			Error:    message,
			Status:   string(sess.Status),
			Messages: s.messagesToResponse(sess.Messages),
		})
	}
	if s.publishPausedRun(sess, runErr) {
		return nil
	}

	if runErr != nil {
		if isCancellationError(runErr) {
			if result.DirectAgent {
				s.persistInterruptedDirectAgentTurn(sess, result.DirectReply, true)
			}
			sess.SetStatus(session.StatusPaused)
			_ = s.sessionManager.Save(sess)
			publishError("Request was canceled before completion")
			return runErr
		}
		if errors.Is(runErr, errSessionProviderConfiguration) {
			sess.AddAssistantMessage(fmt.Sprintf("Unable to start request: %s", runErr.Error()), nil)
			sess.SetStatus(session.StatusFailed)
			_ = s.sessionManager.Save(sess)
			s.refreshSessionSummaryAsync(sess)
			s.triggerSerialSessionQueueIfAdvanceable(sess)
			publishError("Provider configuration error: " + runErr.Error())
			return runErr
		}
		if result.DirectAgent {
			s.persistInterruptedDirectAgentTurn(sess, result.DirectReply, false)
			addDirectAgentFailedAssistantMessage(sess, runErr)
			sess.SetStatus(session.StatusFailed)
			_ = s.sessionManager.Save(sess)
			s.refreshSessionSummaryAsync(sess)
			s.triggerSerialSessionQueueIfAdvanceable(sess)
			publishError("Agent error: " + runErr.Error())
			return runErr
		}
		adaptedErr := s.adaptProviderErrorMessage(result.ProviderType, runErr)
		addRequestFailedAssistantMessage(sess, adaptedErr)
		sess.SetStatus(session.StatusFailed)
		_ = s.sessionManager.Save(sess)
		s.refreshSessionSummaryAsync(sess)
		s.triggerSerialSessionQueueIfAdvanceable(sess)
		publishError("Agent error: " + adaptedErr.Error())
		return adaptedErr
	}

	if result.DirectAgent {
		appendDirectAgentReply(sess, result.DirectReply)
		sess.SetStatus(session.StatusCompleted)
		if result.Status == string(session.StatusInputRequired) || result.Status == string(session.StatusPaused) || result.Status == string(session.StatusWaitingExternal) {
			sess.SetStatus(session.Status(result.Status))
		}
		if err := s.sessionManager.Save(sess); err != nil {
			return fmt.Errorf("failed to save agent response: %w", err)
		}
	}

	s.refreshSessionSummaryAsync(sess)
	if event := s.inputRequiredStreamEvent(sess); event != nil {
		s.publishSessionEvent(sess.ID, *event)
	}
	doneUsage := usageResponseFromLLM(result.Usage)
	s.publishSessionEvent(sess.ID, ChatStreamEvent{
		Type:     "done",
		Content:  result.Content,
		Messages: s.messagesToResponse(sess.Messages),
		Status:   string(sess.Status),
		Usage:    &doneUsage,
	})
	s.triggerSerialSessionQueueIfAdvanceable(sess)
	return nil
}

func (s *Server) sessionRunHTTPError(result sessionRunResult, runErr error) (int, string) {
	if isCancellationError(runErr) {
		return 409, "Request was canceled before completion"
	}
	if errors.Is(runErr, errSessionProviderConfiguration) {
		return 400, "Provider configuration error: " + runErr.Error()
	}
	if result.DirectAgent {
		return 500, "Agent error: " + runErr.Error()
	}
	adaptedErr := s.adaptProviderErrorMessage(result.ProviderType, runErr)
	return 500, "Agent error: " + adaptedErr.Error()
}

func (s *Server) publishPausedRun(sess *session.Session, runErr error) bool {
	if !errors.Is(runErr, agent.ErrTransitionPaused) && !errors.Is(runErr, agent.ErrLowDiskSpace) {
		return false
	}
	if sess.Status == session.StatusRunning {
		sess.SetStatus(session.StatusPaused)
		_ = s.sessionManager.Save(sess)
	}
	s.publishSessionEvent(sess.ID, ChatStreamEvent{
		Type:     "error",
		Error:    runErr.Error(),
		Status:   string(sess.Status),
		Messages: s.messagesToResponse(sess.Messages),
	})
	return true
}

func (s *Server) resumedRunObserver(sess *session.Session, providerType config.ProviderType) func(agent.Event) {
	return func(ev agent.Event) {
		if ev.Type != agent.EventProviderTrace && ev.Type != agent.EventProviderTransition {
			return
		}
		if event, ok := s.agentEventToStreamEvent(sess, providerType, ev); ok && ev.Type == agent.EventProviderTransition {
			s.publishSessionEvent(sess.ID, event)
		}
	}
}
