package http

import (
	"encoding/json"
	"errors"
	"fmt"
	nethttp "net/http"
	"strings"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

var movedSessionMetadataKeys = []string{sessionSkipTelegramSyncKey, sessionNeedsFeedbackKey, "plan_spec"}

var errImportedWorktree = errors.New("failed to create session worktree")

type sessionHistory struct {
	Title              string                     `json:"title,omitempty"`
	Summary            string                     `json:"summary,omitempty"`
	Status             string                     `json:"status,omitempty"`
	TaskProgress       string                     `json:"task_progress,omitempty"`
	Messages           []session.Message          `json:"messages"`
	CompressionEntries []storage.CompressionEntry `json:"compression_entries,omitempty"`
}

type importSessionRequest struct {
	Session CreateSessionRequest `json:"session"`
	History sessionHistory       `json:"history"`
}

type importSessionResponse struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	MessageCount int    `json:"message_count"`
}

func (s *Server) handleImportSession(w nethttp.ResponseWriter, r *nethttp.Request) {
	var req importSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	metadata, err := s.importedSessionMetadata(&req.Session)
	if err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, err.Error())
		return
	}
	if err := validateImportedMessages(req.History.Messages); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, err.Error())
		return
	}
	saved, err := s.importSession(req, metadata)
	if err != nil {
		status := nethttp.StatusInternalServerError
		if errors.Is(err, errImportedWorktree) {
			status = nethttp.StatusBadRequest
		}
		s.errorResponse(w, status, "Failed to import session: "+err.Error())
		return
	}
	logging.LogSession("imported", saved.ID, fmt.Sprintf("agent=%s messages=%d via HTTP", saved.AgentID, len(saved.Messages)))
	s.jsonResponse(w, nethttp.StatusCreated, importSessionResponse{ID: saved.ID, Status: string(saved.Status), MessageCount: len(saved.Messages)})
}

func (s *Server) importSession(req importSessionRequest, metadata map[string]interface{}) (saved *session.Session, err error) {
	agentID := strings.TrimSpace(req.Session.AgentID)
	if agentID == "" {
		agentID = "build"
	}
	sess, err := s.sessionManager.CreateQueued(agentID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			if discardErr := s.discardImportedSession(sess.ID); discardErr != nil {
				err = fmt.Errorf("%v, and the incomplete copy %s was not removed: %w", err, sess.ID, discardErr)
			}
		}
	}()
	sess.ProjectID = &req.Session.ProjectID
	sess.Metadata = metadata
	sess.TaskProgress = req.History.TaskProgress
	for _, msg := range req.History.Messages {
		msg.ID = ""
		sess.AddMessage(msg)
	}
	sess.SetTitle(req.History.Title)
	sess.SetSummary(req.History.Summary)
	sess.SetStatus(importedSessionStatus(req.History.Status))
	s.assignSessionProviderIfUnset(sess)
	if err := s.sessionManager.Save(sess); err != nil {
		return nil, err
	}
	if len(req.History.CompressionEntries) > 0 {
		if err := s.sessionManager.SaveCompressionEntries(sess.ID, req.History.CompressionEntries); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.Session.Worktree) == "" {
		if err := s.createSessionWorktree(sess.ID, req.Session.ProjectID, strings.TrimSpace(req.Session.Branch), strings.TrimSpace(req.Session.BaseRef)); err != nil {
			return nil, fmt.Errorf("%w: %w", errImportedWorktree, err)
		}
	}
	return s.sessionManager.Get(sess.ID)
}

func (s *Server) discardImportedSession(id string) error {
	if err := s.teardownSessionWorktree(id, completeModeDiscard); err != nil {
		logging.Warn("Failed to remove the worktree of an incomplete import: session=%s error=%v", id, err)
	}
	return s.sessionManager.Delete(id)
}

func (s *Server) importedSessionMetadata(req *CreateSessionRequest) (map[string]interface{}, error) {
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	if req.ProjectID == "" {
		return nil, errors.New("project_id is required")
	}
	if _, err := s.store.GetProject(req.ProjectID); err != nil {
		return nil, errors.New("Project not found: " + err.Error())
	}
	taskEffort, err := config.NormalizeSessionTaskEffort(req.TaskEffort)
	if err != nil {
		return nil, err
	}
	metadata := map[string]interface{}{}
	for _, key := range append([]string{"reasoning_effort"}, movedSessionMetadataKeys...) {
		if value, ok := req.Metadata[key]; ok {
			metadata[key] = value
		}
	}
	if taskEffort != "" {
		metadata[sessionTaskEffortMetadataKey] = taskEffort
	}
	switch worktree := strings.TrimSpace(req.Worktree); worktree {
	case "":
	case sessionWorktreeMain, sessionWorktreeNew:
		metadata[sessionWorktreeModeKey] = worktree
		if worktree == sessionWorktreeNew {
			metadata["worktree_branch"] = strings.TrimSpace(req.Branch)
			metadata["worktree_base_ref"] = strings.TrimSpace(req.BaseRef)
		}
	default:
		return nil, errors.New("an imported session cannot join a worktree")
	}
	unifiedAgentID, subAgentID := strings.TrimSpace(req.UnifiedAgentID), strings.TrimSpace(req.SubAgentID)
	if unifiedAgentID != "" {
		_, agentProjectID, err := s.definitionForUnifiedAgent(unifiedAgentID, req.ProjectID)
		if err != nil {
			return nil, errors.New("Unified agent not found: " + unifiedAgentID)
		}
		if !agentVisibleInProjectSession(agentProjectID, req.ProjectID) {
			return nil, errors.New("Unified agent belongs to another project: " + unifiedAgentID)
		}
		metadata["unified_agent_id"], metadata["launch_target"] = unifiedAgentID, "agent"
	}
	if subAgentID != "" {
		subAgent, err := s.store.GetSubAgent(subAgentID)
		if err != nil {
			return nil, errors.New("Sub-agent not found: " + err.Error())
		}
		if !agentVisibleInProjectSession(subAgentProjectID(subAgent), req.ProjectID) {
			return nil, errors.New("Sub-agent belongs to another project: " + subAgentID)
		}
		metadata["sub_agent_id"], metadata["sub_agent_name"] = subAgent.ID, subAgent.Name
	}
	if provider := config.NormalizeProviderRef(req.Provider); provider != "" && unifiedAgentID == "" && subAgentID == "" {
		metadata["provider"], metadata["model"] = provider, s.resolveCreateSessionModel(provider, req.Model)
	}
	return metadata, nil
}

func validateImportedMessages(messages []session.Message) error {
	if len(messages) == 0 {
		return errors.New("history.messages is required")
	}
	for i, msg := range messages {
		switch msg.Role {
		case "user", "assistant", "tool", "system":
		default:
			return fmt.Errorf("message %d has an unknown role %q", i+1, msg.Role)
		}
		for _, img := range msg.Images {
			if img.Path != "" {
				return fmt.Errorf("message %d has an image file reference instead of its data", i+1)
			}
			if img.DataBase64 == "" && img.URL == "" {
				return fmt.Errorf("message %d has an image without data", i+1)
			}
			if err := img.Validate(); err != nil {
				return fmt.Errorf("message %d: %w", i+1, err)
			}
		}
	}
	return nil
}

func importedSessionStatus(status string) session.Status {
	switch status := session.Status(status); status {
	case session.StatusCompleted, session.StatusFailed:
		return status
	default:
		return session.StatusPaused
	}
}
