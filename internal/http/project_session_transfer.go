package http

import (
	"context"
	"encoding/json"
	nethttp "net/http"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const movedToSessionIDKey = "moved_to_session_id"

type transferSessionsRequest struct {
	DeviceID         string   `json:"device_id"`
	SessionIDs       []string `json:"session_ids"`
	UnifiedAgentID   string   `json:"unified_agent_id,omitempty"`
	UseDeviceDefault bool     `json:"use_device_default,omitempty"`
}

type movedSession struct {
	SessionID       string `json:"session_id"`
	RemoteSessionID string `json:"remote_session_id"`
}

type skippedSession struct {
	SessionID      string `json:"session_id"`
	Reason         string `json:"reason"`
	AgentMissingID string `json:"agent_missing_id,omitempty"`
}

type transferSessionsResponse struct {
	Moved   []movedSession   `json:"moved"`
	Skipped []skippedSession `json:"skipped"`
}

type sessionTransfer struct {
	server           *Server
	project          *storage.Project
	device           projectDevice
	remoteProjectID  string
	unavailable      string
	unifiedAgentID   string
	useDeviceDefault bool
	missingAgentID   string
}

func (s *Server) handleTransferProjectSessions(w nethttp.ResponseWriter, r *nethttp.Request) {
	project, ok := s.projectFromRequest(w, r)
	if !ok {
		return
	}
	var req transferSessionsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	device, ok := s.findProjectDevice(project, req.DeviceID)
	if !ok {
		s.errorResponse(w, nethttp.StatusBadRequest, "The project has no folder on this device")
		return
	}
	// A closed browser tab must not interrupt a move between the remote create and the local removal.
	ctx := context.WithoutCancel(r.Context())
	if strings.TrimSpace(req.UnifiedAgentID) != "" && req.UseDeviceDefault {
		s.errorResponse(w, nethttp.StatusBadRequest, "Choose either an agent or the device default, not both")
		return
	}
	transfer := &sessionTransfer{
		server:           s,
		project:          project,
		device:           device,
		unifiedAgentID:   strings.TrimSpace(req.UnifiedAgentID),
		useDeviceDefault: req.UseDeviceDefault,
	}
	resp := transferSessionsResponse{Moved: []movedSession{}, Skipped: []skippedSession{}}
	seen := map[string]bool{}
	for _, id := range req.SessionIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		remoteID, reason := transfer.move(ctx, id)
		if reason != "" {
			resp.Skipped = append(resp.Skipped, skippedSession{SessionID: id, Reason: reason, AgentMissingID: transfer.missingAgentID})
			continue
		}
		resp.Moved = append(resp.Moved, movedSession{SessionID: id, RemoteSessionID: remoteID})
	}
	if len(seen) == 0 {
		s.errorResponse(w, nethttp.StatusBadRequest, "session_ids is required")
		return
	}
	s.jsonResponse(w, nethttp.StatusOK, resp)
}

func (t *sessionTransfer) move(ctx context.Context, id string) (remoteID string, skipReason string) {
	s := t.server
	t.missingAgentID = ""
	resumeScope := ""
	defer func() {
		// Workers skipped the session while it was claimed, and they need the lease released first.
		if resumeScope != "" {
			s.triggerSerialSessionQueue(resumeScope)
		}
	}()
	_, release, err := s.sessionManager.AcquireRun(ctx, id)
	if err != nil {
		return "", "the session is busy"
	}
	defer release()
	defer s.beginSessionMove(id)()
	sess, err := s.sessionManager.Get(id)
	if err != nil {
		return "", "the session was not found"
	}
	if reason := s.transferBlockReason(sess, t.project.ID); reason != "" {
		return "", reason
	}
	scope := serialQueueScopeForSession(sess)
	if !s.claimQueuedSession(id, scope) {
		return "", "the session is starting"
	}
	defer func() {
		s.releaseSerialQueueClaim(id)
		if skipReason != "" && sessionIsSerialQueuedAutoRun(sess) {
			resumeScope = scope
		}
	}()

	req, history, reason := s.remoteRequestForSession(sess, t.project, t.device)
	if reason != "" {
		return "", reason
	}
	if t.useDeviceDefault {
		req.UnifiedAgentID = ""
	} else if t.unifiedAgentID != "" {
		req.UnifiedAgentID = t.unifiedAgentID
	}
	if t.unavailable != "" {
		return "", t.unavailable
	}
	if t.remoteProjectID == "" {
		t.remoteProjectID, err = t.device.ensureProject(ctx, t.project.Name)
		if err != nil {
			t.unavailable = remoteDeviceError(t.device, "failed to open the project", err)
			return "", t.unavailable
		}
	}
	req.ProjectID = t.remoteProjectID
	if history != nil {
		remoteID, err = t.device.importSession(ctx, req, history)
	} else {
		remoteID, _, err = t.device.createSession(ctx, req)
	}
	if err != nil {
		if !remoteRequestNotApplied(err) {
			t.unavailable = remoteDeviceError(t.device, "not tried after an earlier session got no response", err)
			return "", remoteDeviceError(t.device, "no confirmed response, a copy may exist on the device", err)
		}
		if remoteAgentMissing(err) {
			t.missingAgentID = req.UnifiedAgentID
		}
		return "", remoteDeviceError(t.device, "failed to create the session", err)
	}
	moved := map[string]interface{}{
		"moved_to_device_id":   t.device.ID,
		"moved_to_device_name": t.device.Name,
		movedToSessionIDKey:    remoteID,
	}
	finish := s.dismissLeasedQueuedSession
	if history != nil {
		finish = func(id string, now time.Time, moved map[string]interface{}) bool {
			return s.archiveMovedSession(id, len(history.Messages), now, moved)
		}
	}
	if finish(id, time.Now(), moved) {
		return remoteID, ""
	}
	if err := t.device.deleteSession(ctx, remoteID); err != nil {
		return "", remoteDeviceError(t.device, "failed to remove the local session, and a copy remains on the device as "+remoteID, err)
	}
	return "", "failed to remove the local session, so the copy on the device was deleted"
}

func (s *Server) transferBlockReason(sess *session.Session, projectID string) string {
	switch {
	case sess.ProjectID == nil || strings.TrimSpace(*sess.ProjectID) != projectID:
		return "the session belongs to another project"
	case sessionArchivedAt(sess) != nil:
		return "the session is archived"
	case s.sessionIsBusy(sess):
		return "the session is running"
	case s.sessionWaitsForSlot(sess.ID):
		return "the session is starting"
	case sessionPromptEditing(sess):
		return "the session prompt is being edited"
	case metadataString(sess.Metadata["docker_agent_id"]) != "":
		return "the session uses a local Docker agent"
	case s.sessionWorktree(sess) != nil:
		return "the session uses an existing worktree"
	case !sessionNeverStarted(sess):
		return s.startedSessionBlockReason(sess)
	}
	return ""
}

// sessionWaitsForSlot finds chat sessions (Telegram) whose waiting caller holds no run lease and
// starts them from its own in-memory copy.
func (s *Server) sessionWaitsForSlot(id string) bool {
	st := s.concurrencyState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.waiters[id]) > 0
}

// claimQueuedSession hides the session from queue workers. The run lease alone also stops them, but a
// worker would pick the leased session again in a busy loop for as long as the remote call lasts.
func (s *Server) claimQueuedSession(id, scope string) bool {
	s.serialQueueMu.Lock()
	defer s.serialQueueMu.Unlock()
	if _, taken := s.serialQueueClaimed[id]; taken {
		return false
	}
	if s.serialQueueClaimed == nil {
		s.serialQueueClaimed = map[string]string{}
	}
	s.serialQueueClaimed[id] = scope
	return true
}

func (s *Server) remoteRequestForSession(sess *session.Session, project *storage.Project, device projectDevice) (CreateSessionRequest, *sessionHistory, string) {
	req := CreateSessionRequest{
		AgentID:        sess.AgentID,
		UnifiedAgentID: metadataString(sess.Metadata["unified_agent_id"]),
		SubAgentID:     metadataString(sess.Metadata["sub_agent_id"]),
		Provider:       metadataString(sess.Metadata["provider"]),
		Model:          metadataString(sess.Metadata["model"]),
		TaskEffort:     sessionTaskEffort(sess),
		Worktree:       metadataString(sess.Metadata[sessionWorktreeModeKey]),
		Branch:         metadataString(sess.Metadata["worktree_branch"]),
		BaseRef:        metadataString(sess.Metadata["worktree_base_ref"]),
		Queued:         true,
		QueuePaused:    sessionIsQueuePaused(sess),
		Metadata:       map[string]interface{}{},
	}
	if req.QueuePaused || sessionIsSerialQueuedAutoRun(sess) {
		req.QueueMode = sessionQueueModeSerial
	}
	setRemoteReasoningEffort(&req, sessionReasoningEffort(sess))
	for _, key := range movedSessionMetadataKeys {
		if value, ok := sess.Metadata[key]; ok {
			req.Metadata[key] = value
		}
	}
	if !sessionNeverStarted(sess) {
		history, reason := s.historyForRemote(sess, project, device)
		return req, history, reason
	}
	var parts []string
	for _, msg := range sess.Messages {
		if msg.Role != "user" {
			continue
		}
		if msg.Metadata[session.MessageLLMContentKey] != nil {
			return req, nil, "the session has channel context that cannot be moved"
		}
		if strings.TrimSpace(msg.Content) != "" {
			parts = append(parts, msg.Content)
		}
		for _, img := range msg.Images {
			payload, err := remoteImagePayload(img)
			if err != nil {
				return req, nil, "failed to read an attached image: " + err.Error()
			}
			req.Images = append(req.Images, payload)
		}
	}
	if len(parts) == 0 && len(req.Images) == 0 {
		return req, nil, "the session has no message"
	}
	req.Task = mapProjectFolder(strings.Join(parts, "\n\n"), project.Folder, device.Folder)
	// The remote would read "/now" or "/queue" as a command and change the queue state.
	if _, _, ok := leadingSessionQueueDirective(req.Task); ok {
		return req, nil, "the message starts with a queue command"
	}
	return req, nil, ""
}

func sessionMovedToDevice(sess *session.Session) bool {
	return metadataString(sess.Metadata[movedToSessionIDKey]) != ""
}
