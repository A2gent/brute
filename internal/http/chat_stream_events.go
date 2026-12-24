package http

import (
	"encoding/json"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
)

func (s *Server) agentEventToStreamEvent(sess *session.Session, providerType config.ProviderType, ev agent.Event) (ChatStreamEvent, bool) {
	switch ev.Type {
	case agent.EventProviderTransition:
		return ChatStreamEvent{Type: "provider_transition", Transition: ev.Transition, Status: string(sess.Status)}, true
	case agent.EventAssistantDelta:
		return ChatStreamEvent{
			Type:       "assistant_delta",
			TurnID:     ev.TurnID,
			Provenance: ev.Provenance,
			Delta:      ev.Delta,
		}, true
	case agent.EventToolExecuting:
		toolCalls := make([]StreamToolCallEvent, len(ev.ToolCalls))
		for i, tc := range ev.ToolCalls {
			toolCalls[i] = StreamToolCallEvent{
				ID:               tc.ID,
				Name:             tc.Name,
				Input:            json.RawMessage(tc.Input),
				ThoughtSignature: tc.ThoughtSignature,
			}
		}
		return ChatStreamEvent{
			Type:      "tool_executing",
			Step:      ev.Step,
			Message:   streamLastMessageResponse(s, sess),
			ToolCalls: toolCalls,
			// A tool_executing event fires right after an LLM turn refreshed the
			// prompt-cache window, so stream the new expiry to reset the UI countdown
			// live instead of waiting for the run to finish.
			PromptCache: sessionPromptCache(sess, s.config),
		}, true
	case agent.EventToolProgress:
		if ev.ToolProgress == nil {
			return ChatStreamEvent{}, false
		}
		return ChatStreamEvent{
			Type: "tool_progress",
			Step: ev.Step,
			ToolProgress: &StreamToolProgressEvent{
				ToolCallID: ev.ToolProgress.ToolCallID,
				ToolName:   ev.ToolProgress.ToolName,
				Status:     ev.ToolProgress.Status,
				Content:    ev.ToolProgress.Content,
				Metadata:   ev.ToolProgress.Metadata,
			},
		}, true
	case agent.EventToolCompleted:
		event := ChatStreamEvent{
			Type:        "tool_completed",
			Step:        ev.Step,
			Status:      string(sess.Status),
			PromptCache: sessionPromptCache(sess, s.config),
		}
		// A user note injected while tools ran is merged after their result, so the
		// last message is not always the tool one.
		for i := len(sess.Messages) - 1; i >= 0; i-- {
			if sess.Messages[i].Role == "tool" {
				msg := s.messageToResponse(sess.Messages[i])
				event.Message = &msg
				break
			}
		}
		return event, true
	case agent.EventStepCompleted:
		return ChatStreamEvent{
			Type: "step_completed",
			Step: ev.Step,
		}, true
	case agent.EventProviderTrace:
		if ev.Provider == nil {
			return ChatStreamEvent{}, false
		}
		// Provider traces mutate session metadata and must happen in every run mode so
		// background streams and direct POST streams stay consistent.
		s.applyProviderTraceToSession(sess, providerType, ev.Provider)
		return ChatStreamEvent{
			Type: "provider_trace",
			Step: ev.Step,
			Provider: &StreamProviderEvent{
				Provider:      ev.Provider.Provider,
				Model:         ev.Provider.Model,
				Attempt:       ev.Provider.Attempt,
				MaxAttempts:   ev.Provider.MaxAttempts,
				NodeIndex:     ev.Provider.NodeIndex,
				TotalNodes:    ev.Provider.TotalNodes,
				Phase:         ev.Provider.Phase,
				Reason:        ev.Provider.Reason,
				FallbackTo:    ev.Provider.FallbackTo,
				FallbackModel: ev.Provider.FallbackModel,
				Recovered:     ev.Provider.Recovered,
			},
		}, true
	case agent.EventUsage:
		usage := usageResponseFromLLM(ev.Usage)
		return ChatStreamEvent{Type: "usage", Step: ev.Step, Usage: &usage}, true
	case agent.EventLLMRuntime:
		return runtimeAgentEventToStreamEvent(ev)
	default:
		return ChatStreamEvent{}, false
	}
}

func runtimeAgentEventToStreamEvent(ev agent.Event) (ChatStreamEvent, bool) {
	if ev.Runtime == nil {
		return ChatStreamEvent{}, false
	}
	runtime := ev.Runtime
	switch runtime.Type {
	case llm.StreamEventReasoningDelta:
		return ChatStreamEvent{
			Type:       "reasoning_delta",
			TurnID:     ev.TurnID,
			Provenance: ev.Provenance,
			Step:       ev.Step,
			Delta:      runtime.ReasoningDelta,
		}, true
	case llm.StreamEventToolStarted, llm.StreamEventToolUpdated, llm.StreamEventToolInputCompleted, llm.StreamEventToolCompleted:
		return ChatStreamEvent{
			Type:       string(runtime.Type),
			TurnID:     ev.TurnID,
			Provenance: ev.Provenance,
			Step:       ev.Step,
			RuntimeTool: &StreamRuntimeToolEvent{
				ID:        runtime.ToolCallID,
				Name:      runtime.ToolCallName,
				Index:     runtime.ToolCallIndex,
				InputJSON: runtime.ToolInputDelta,
				StartedAt: runtime.ToolStartedAt,
			},
		}, true
	case llm.StreamEventToolOutput:
		return ChatStreamEvent{
			Type:       "tool_output",
			TurnID:     ev.TurnID,
			Provenance: ev.Provenance,
			Step:       ev.Step,
			ToolResult: &StreamToolResultEvent{
				ToolCallID: runtime.ToolCallID,
				Name:       runtime.ToolCallName,
				Content:    runtime.ToolOutput,
				IsError:    runtime.ToolIsError,
				DurationMs: runtime.ToolDurationMS,
			},
		}, true
	case llm.StreamEventCost:
		return ChatStreamEvent{
			Type:       "cost",
			TurnID:     ev.TurnID,
			Provenance: ev.Provenance,
			Step:       ev.Step,
			Cost: &StreamRuntimeCostEvent{
				TotalCostUSD:  runtime.TotalCostUSD,
				DurationMS:    runtime.DurationMS,
				DurationAPIMS: runtime.DurationAPIMS,
				NumTurns:      runtime.NumTurns,
			},
		}, true
	case llm.StreamEventRuntimeWarning:
		return ChatStreamEvent{
			Type:       "runtime_warning",
			TurnID:     ev.TurnID,
			Provenance: ev.Provenance,
			Step:       ev.Step,
			RuntimeWarning: &StreamRuntimeWarningPayload{
				Status:  runtime.RuntimeStatus,
				Message: runtime.RuntimeWarning,
			},
		}, true
	default:
		return ChatStreamEvent{}, false
	}
}
