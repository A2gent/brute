// agent_hooks.go turns the local agent's own session lifecycle into hook events, so a
// finished session can start another one without any external webhook.
package http

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/hooks"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const (
	// WHY: a cancelled run is saved as failed and then paused, and a follow-up message can
	// restart a completed session at once. Only a status that survives this delay is an event.
	agentHookSettleDelay = 2 * time.Second
	// Caesar's ID for the default agent, whose sessions store no agent ID.
	builtInHostAgentID = "builtin:host-agent"
)

func agentHookEventType(status session.Status) string {
	switch status {
	case session.StatusCompleted:
		return hooks.TypeSessionCompleted
	case session.StatusFailed:
		return hooks.TypeSessionFailed
	case session.StatusInputRequired:
		return hooks.TypeSessionInputRequired
	}
	return ""
}

// trackAgentHookSession runs under the session write lock, so it only records the
// running -> settled transition and leaves loading and dispatch to the timer.
func (s *Server) trackAgentHookSession(change session.Change) {
	if change.Kind == session.ChangeDeleted {
		s.agentHookRuns.Delete(change.ID)
		return
	}
	if change.Session == nil {
		return
	}
	if change.Session.Status == session.StatusRunning {
		s.agentHookRuns.Store(change.ID, struct{}{})
		return
	}
	if _, ran := s.agentHookRuns.LoadAndDelete(change.ID); !ran || agentHookEventType(change.Session.Status) == "" {
		return
	}
	id := change.ID
	time.AfterFunc(agentHookSettleDelay, func() { s.dispatchAgentHooks(id) })
}

func (s *Server) dispatchAgentHooks(sessionID string) {
	if s.sessionRunParentContext().Err() != nil {
		return
	}
	jobsList, err := s.store.ListJobs()
	if err != nil {
		logging.Warn("Failed to list hooks for session %s: %v", sessionID, err)
		return
	}
	jobsList = slices.DeleteFunc(jobsList, func(job *storage.RecurringJob) bool {
		return !job.Enabled || job.TriggerType != jobTriggerWebhook || job.TriggerSource != hooks.SourceAgent
	})
	if len(jobsList) == 0 {
		return
	}
	sess, err := s.sessionManager.Get(sessionID)
	if err != nil || agentHookEventType(sess.Status) == "" {
		return
	}
	if isSubAgentSession(sess) {
		return
	}
	ev := s.agentHookEvent(sess)
	for _, job := range jobsList {
		if job.ProjectID != nil && *job.ProjectID != "" && (sess.ProjectID == nil || *sess.ProjectID != *job.ProjectID) {
			continue
		}
		if slices.Contains(ev.Chain, job.ID) && !hookMayRepeat(job, ev) {
			continue
		}
		res := s.acceptHookEvent(job, ev)
		logging.Info("Session %s %s for hook %q: %s %s", sess.ID, ev.Type, job.Name, res.Status, res.Reason)
	}
}

// isSubAgentSession reports sessions that are steps of their parent, whose own completion
// is the event. Review and continuation links also have a parent, but the user starts them.
func isSubAgentSession(sess *session.Session) bool {
	if sess.ParentID == nil || *sess.ParentID == "" {
		return false
	}
	linkType := metadataString(sess.Metadata["link_type"])
	return linkType != "review" && linkType != "continuation"
}

// callerHookChain keeps the lineage when an agent starts a loop itself (recurring_jobs run_now).
func (s *Server) callerHookChain(ctx context.Context) []string {
	sessionID, _ := ctx.Value("session_id").(string)
	if sessionID == "" {
		return nil
	}
	caller, err := s.sessionManager.GetForDisplay(sessionID, false)
	if err != nil {
		return nil
	}
	return caller.HookChain()
}

func agentHookAgentID(sess *session.Session) string {
	for _, key := range []string{"unified_agent_id", "docker_agent_id"} {
		if id := strings.TrimSpace(metadataString(sess.Metadata[key])); id != "" {
			return id
		}
	}
	return builtInHostAgentID
}

func (s *Server) agentHookEvent(sess *session.Session) hooks.Event {
	eventType := agentHookEventType(sess.Status)
	jobID := ""
	if sess.JobID != nil {
		jobID = *sess.JobID
	}
	request, lastMessageID := "", ""
	if first := sess.InitialUserMessage(); first != nil {
		request = first.Content
	}
	if len(sess.Messages) > 0 {
		lastMessageID = sess.Messages[len(sess.Messages)-1].ID
	}
	// A follow-up message makes a hook-started session a new piece of work with its own root.
	root := metadataString(sess.Metadata[session.HookRootKey])
	if root == "" || sess.HasFollowUpMessage() {
		root = sess.ID + ":" + lastMessageID
	}
	projectID, projectName, _ := s.promptProject(sess)
	body, _ := json.MarshalIndent(map[string]string{
		"session_id": sess.ID,
		"title":      sess.Title,
		"status":     string(sess.Status),
		"agent_id":   metadataString(sess.Metadata["unified_agent_id"]),
		"loop_id":    jobID,
		"project_id": projectID,
		"project":    projectName,
		"request":    clipHookText(request, 1000),
		"result":     clipHookText(lastAssistantContent(sess), 4000),
	}, "", "  ")
	return hooks.Event{
		Source:     hooks.SourceAgent,
		Type:       eventType,
		RawType:    eventType,
		DeliveryID: strings.Join([]string{sess.ID, eventType, lastMessageID}, ":"),
		Title:      sess.Title,
		Actor:      metadataString(sess.Metadata["unified_agent_id"]),
		Body:       body,
		AgentID:    agentHookAgentID(sess),
		JobID:      jobID,
		Chain:      sess.HookChain(),
		Root:       root,
	}
}

func clipHookText(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "... (truncated)"
}
