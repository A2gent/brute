// session_responses.go keeps session/message response shaping separate from request handling.
package http

import (
	"strings"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

func (s *Server) sessionToResponse(sess *session.Session) SessionResponse {
	parentID := ""
	if sess.ParentID != nil {
		parentID = *sess.ParentID
	}
	projectID := ""
	if sess.ProjectID != nil {
		projectID = *sess.ProjectID
	}
	jobID := ""
	if sess.JobID != nil {
		jobID = *sess.JobID
	}
	provider, model := sessionProviderAndModel(sess)
	routedProvider, routedModel := sessionRoutedProviderAndModel(sess)
	routedRule, routedReason := sessionRoutingRuleAndReason(sess)
	fallbackActiveProvider, fallbackActiveModel := sessionFallbackActiveProviderAndModel(sess)
	snapshot := sessionSystemPromptSnapshot(sess)
	var snapshotPayload *SystemPromptSnapshotPayload
	if snapshot != nil {
		blocks := make([]SystemPromptBlockSnapshotPayload, len(snapshot.Blocks))
		for i, block := range snapshot.Blocks {
			blocks[i] = SystemPromptBlockSnapshotPayload{
				Type:            block.Type,
				Value:           block.Value,
				Enabled:         block.Enabled,
				ResolvedContent: block.ResolvedContent,
				SourcePath:      block.SourcePath,
				Error:           block.Error,
				EstimatedTokens: block.EstimatedTokens,
			}
		}
		snapshotPayload = &SystemPromptSnapshotPayload{
			BasePrompt:        snapshot.BasePrompt,
			CombinedPrompt:    snapshot.CombinedPrompt,
			BaseEstimated:     snapshot.BaseEstimated,
			CombinedEstimated: snapshot.CombinedEstimated,
			ToolsEstimated:    snapshot.ToolsEstimated,
			Blocks:            blocks,
		}
	}
	inputTokens, outputTokens := sessionInputOutputTokens(sess)
	totalTokens := inputTokens + outputTokens
	cachedInputTokens := int(metadataNumber(sess.Metadata, "total_cached_input_tokens"))
	reasoningTokens := int(metadataNumber(sess.Metadata, "total_reasoning_tokens"))
	currentContextTokens := sessionCurrentContextTokens(sess)
	modelContextWindow := int(metadataNumber(sess.Metadata, "context_window"))
	if config.IsClaudeProviderRef(provider) || provider == string(config.ProviderLMStudio) || provider == string(config.ProviderOpenRouter) {
		// Re-resolve limits for existing sessions too; historical metadata can
		// contain provider-wide defaults instead of the model's actual limit.
		modelContextWindow = config.ResolveContextWindowForRef(provider, s.config.Providers[config.NormalizeProviderRef(provider)], model)
	} else if fallbackActiveProvider != "" {
		// Older fallback-chain sessions persisted the chain-wide minimum; show the
		// window of the node that is actually answering.
		if window := s.fallbackNodeContextWindow(config.FallbackChainNode{Provider: fallbackActiveProvider, Model: fallbackActiveModel}); window > 0 {
			modelContextWindow = window
		}
	} else if routedProvider == string(config.ProviderLMStudio) || routedProvider == string(config.ProviderOpenRouter) {
		modelContextWindow = config.ResolveContextWindowForRef(routedProvider, s.config.Providers[routedProvider], routedModel)
	}
	if modelContextWindow <= 0 {
		answeringProvider, answeringModel := sessionAnsweringLLMForContext(
			sess, provider, model, fallbackActiveProvider, fallbackActiveModel, routedProvider, routedModel,
		)
		if answeringProvider != "" {
			if window := s.resolveContextWindowForProvider(config.ProviderType(config.NormalizeProviderRef(answeringProvider)), answeringModel); window > 0 {
				modelContextWindow = window
			}
		}
	}
	isOutbound, targetAgentID, targetAgentName := sessionA2AOutboundMeta(sess)
	worktree, mainFolder := s.sessionWorktreeFields(sess)
	channel, channelDetail := sessionChannel(sess)

	return SessionResponse{
		RunModeDecision:        sess.RunModeDecision(),
		ID:                     sess.ID,
		AgentID:                sess.AgentID,
		ParentID:               parentID,
		LinkType:               sessionLinkType(sess),
		JobID:                  jobID,
		JobTriggerType:         s.sessionJobTriggerType(jobID),
		Channel:                channel,
		ChannelDetail:          channelDetail,
		ProjectID:              projectID,
		Provider:               provider,
		Model:                  model,
		ReasoningEffort:        sessionReasoningEffort(sess),
		TaskEffort:             sessionTaskEffort(sess),
		RoutedProvider:         routedProvider,
		RoutedModel:            routedModel,
		RoutedRule:             routedRule,
		RoutedReason:           routedReason,
		FallbackActiveProvider: fallbackActiveProvider,
		FallbackActiveModel:    fallbackActiveModel,
		Title:                  sess.Title,
		Summary:                sess.Summary,
		Status:                 string(sess.Status),
		ActiveRuns:             s.activeSessionRunCount(sess.ID),
		TotalTokens:            totalTokens,
		InputTokens:            inputTokens,
		OutputTokens:           outputTokens,
		CachedInputTokens:      cachedInputTokens,
		ReasoningTokens:        reasoningTokens,
		CurrentContextTokens:   currentContextTokens,
		ModelContextWindow:     modelContextWindow,
		RunDurationSeconds:     sessionRunDurationSeconds(sess.CreatedAt, sess.UpdatedAt, string(sess.Status)),
		TaskProgress:           sess.TaskProgress,
		ToolCallCount:          s.sessionToolCallCount(sess),
		ProviderFailures:       sessionProviderFailures(sess.Metadata),
		PromptCache:            sessionPromptCache(sess, s.config),
		CreatedAt:              sess.CreatedAt,
		UpdatedAt:              sess.UpdatedAt,
		ArchivedAt:             sessionArchivedAt(sess),
		Messages:               s.messagesToResponse(sess.Messages),
		InitialUserMessage:     s.initialUserMessageToResponse(sess),
		SystemPromptSnapshot:   snapshotPayload,
		Metadata:               cloneResponseMetadata(sess.Metadata),
		A2AOutbound:            isOutbound,
		A2ATargetAgentID:       targetAgentID,
		A2ATargetAgentName:     targetAgentName,
		Worktree:               worktree,
		MainFolder:             mainFolder,
		Waiting:                s.sessionWaitingPayload(sess.ID, sess.Status),
	}
}

func (s *Server) sessionJobTriggerType(jobID string) string {
	if jobID == "" || s.store == nil {
		return ""
	}
	job, err := s.store.GetJob(jobID)
	if err != nil || job == nil {
		return ""
	}
	return normalizeJobTriggerType(job.TriggerType)
}

func (s *Server) initialUserMessageToResponse(sess *session.Session) *MessageResponse {
	msg, err := s.sessionManager.InitialUserMessage(sess)
	if err != nil {
		logging.Warn("Failed to load initial user message for session %s: %v", sess.ID, err)
		return nil
	}
	if msg == nil {
		return nil
	}
	resp := s.messageToResponse(*msg)
	return &resp
}

func (s *Server) messagesToResponse(messages []session.Message) []MessageResponse {
	resp := make([]MessageResponse, len(messages))
	for i, m := range messages {
		resp[i] = s.messageToResponse(m)
	}
	return resp
}

func (s *Server) messageToResponse(m session.Message) MessageResponse {
	msg := MessageResponse{
		Provenance: m.Provenance,
		ID:         m.ID,
		Role:       m.Role,
		Content:    m.Content,
		Images:     sessionImagesToPayload(m.Images),
		Metadata:   cloneResponseMetadata(m.Metadata),
		Timestamp:  m.Timestamp,
	}

	if len(m.ToolCalls) > 0 {
		msg.ToolCalls = make([]ToolCallResponse, len(m.ToolCalls))
		for j, tc := range m.ToolCalls {
			msg.ToolCalls[j] = ToolCallResponse{
				ID:               tc.ID,
				Name:             tc.Name,
				Input:            tc.Input,
				ThoughtSignature: tc.ThoughtSignature,
			}
		}
	}

	if len(m.ToolResults) > 0 {
		msg.ToolResults = make([]ToolResultResponse, len(m.ToolResults))
		for j, tr := range m.ToolResults {
			msg.ToolResults[j] = ToolResultResponse{
				ToolCallID: tr.ToolCallID,
				Content:    tr.Content,
				IsError:    tr.IsError,
				Metadata:   cloneResponseMetadata(tr.Metadata),
				Name:       tr.Name,
				DurationMs: tr.DurationMs,
			}
		}
	}

	return msg
}

func cloneResponseMetadata(metadata map[string]interface{}) map[string]interface{} {
	if metadata == nil {
		return nil
	}
	cloned := make(map[string]interface{}, len(metadata))
	for key, value := range metadata {
		cloned[key] = cloneResponseValue(value)
	}
	return cloned
}

func cloneResponseValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return cloneResponseMetadata(typed)
	case []interface{}:
		if typed == nil {
			return typed
		}
		cloned := make([]interface{}, len(typed))
		for i, item := range typed {
			cloned[i] = cloneResponseValue(item)
		}
		return cloned
	default:
		return value
	}
}

func sessionImagesToPayload(images []session.ImageAttachment) []MessageImagePayload {
	if len(images) == 0 {
		return nil
	}
	out := make([]MessageImagePayload, 0, len(images))
	for _, img := range images {
		out = append(out, MessageImagePayload{
			Path: img.Path, SHA256: img.SHA256, Width: img.Width, Height: img.Height,
			Name:       img.Name,
			MediaType:  img.MediaType,
			DataBase64: img.DataBase64,
			URL:        img.URL,
		})
	}
	return out
}

// sessionChannel reports the outside channel a session is linked to, taken from the session metadata the
// integrations write (integration_provider, telegram_topic_name).
func sessionChannel(sess *session.Session) (channel string, detail string) {
	if sess == nil || sess.Metadata == nil {
		return "", ""
	}
	channel = strings.ToLower(strings.TrimSpace(metadataString(sess.Metadata["integration_provider"])))
	if channel == "telegram" {
		detail = strings.TrimSpace(metadataString(sess.Metadata["telegram_topic_name"]))
	}
	return channel, detail
}
