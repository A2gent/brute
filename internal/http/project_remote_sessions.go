package http

import (
	"context"
	"encoding/json"
	"errors"
	nethttp "net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

type remoteProjectSessions struct {
	DeviceID        string            `json:"device_id"`
	Name            string            `json:"name"`
	URL             string            `json:"url"`
	Folder          string            `json:"folder"`
	Online          bool              `json:"online"`
	Error           string            `json:"error,omitempty"`
	RemoteProjectID string            `json:"remote_project_id,omitempty"`
	Sessions        []json.RawMessage `json:"sessions"`
}

type createRemoteSessionRequest struct {
	DeviceID string               `json:"device_id"`
	Session  CreateSessionRequest `json:"session"`
}

type createRemoteSessionResponse struct {
	DeviceID  string                 `json:"device_id"`
	URL       string                 `json:"url"`
	ProjectID string                 `json:"project_id"`
	Session   map[string]interface{} `json:"session"`
	Warning   string                 `json:"warning,omitempty"`
}

func (s *Server) projectFromRequest(w nethttp.ResponseWriter, r *nethttp.Request) (*storage.Project, bool) {
	project, err := s.store.GetProject(chi.URLParam(r, "projectID"))
	if err != nil {
		s.errorResponse(w, nethttp.StatusNotFound, "Project not found: "+err.Error())
		return nil, false
	}
	return project, true
}

func (s *Server) handleListProjectRemoteSessions(w nethttp.ResponseWriter, r *nethttp.Request) {
	project, ok := s.projectFromRequest(w, r)
	if !ok {
		return
	}
	query := url.Values{}
	for _, key := range []string{"search", "include_metadata", "metadata_keys", "archived"} {
		if value := r.URL.Query().Get(key); value != "" {
			query.Set(key, value)
		}
	}
	devices := s.projectDevices(project)
	out := make([]remoteProjectSessions, len(devices))
	var wg sync.WaitGroup
	for i, device := range devices {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = listRemoteProjectSessions(r.Context(), device, query)
		}()
	}
	wg.Wait()
	s.jsonResponse(w, nethttp.StatusOK, map[string]interface{}{"devices": out})
}

func listRemoteProjectSessions(ctx context.Context, device projectDevice, filters url.Values) remoteProjectSessions {
	ctx, cancel := context.WithTimeout(ctx, remoteProjectReadTimeout)
	defer cancel()
	out := remoteProjectSessions{DeviceID: device.ID, Name: device.Name, URL: device.URL, Folder: device.Folder, Sessions: []json.RawMessage{}}
	fail := func(err error) remoteProjectSessions {
		var statusErr *remoteStatusError
		out.Online = errors.As(err, &statusErr)
		out.Error = err.Error()
		return out
	}
	projectID, err := device.findProjectID(ctx)
	if err != nil {
		return fail(err)
	}
	out.Online = true
	out.RemoteProjectID = projectID
	if projectID == "" {
		return out
	}
	query := url.Values{"project_id": {projectID}}
	for key, values := range filters {
		query[key] = values
	}
	var sessions []json.RawMessage
	if err := device.call(ctx, remoteProjectReadTimeout, nethttp.MethodGet, "/sessions?"+query.Encode(), nil, &sessions); err != nil {
		return fail(err)
	}
	if sessions != nil {
		out.Sessions = sessions
	}
	return out
}

func (s *Server) handleCreateProjectRemoteSession(w nethttp.ResponseWriter, r *nethttp.Request) {
	project, ok := s.projectFromRequest(w, r)
	if !ok {
		return
	}
	var body createRemoteSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	device, ok := s.findProjectDevice(project, body.DeviceID)
	if !ok {
		s.errorResponse(w, nethttp.StatusBadRequest, "The project has no folder on this device")
		return
	}
	req := body.Session
	if err := s.prepareRemoteSessionRequest(&req, project, device); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, err.Error())
		return
	}
	startNow := planRemoteStart(&req)

	// A closed browser tab must not leave a session created but never started.
	ctx := context.WithoutCancel(r.Context())
	projectID, err := device.ensureProject(ctx, project.Name)
	if err != nil {
		s.errorResponse(w, nethttp.StatusBadGateway, remoteDeviceError(device, "failed to open the project", err))
		return
	}
	req.ProjectID = projectID
	id, created, err := device.createSession(ctx, req)
	if err != nil {
		action := "failed to create the session"
		if !remoteRequestNotApplied(err) {
			action = "no confirmed response, the session may exist on the device"
		}
		s.errorResponse(w, nethttp.StatusBadGateway, remoteDeviceError(device, action, err))
		return
	}
	resp := createRemoteSessionResponse{DeviceID: device.ID, URL: device.URL, ProjectID: projectID, Session: created}
	resolvedNow := req.QueueMode == sessionQueueModeAuto && created["status"] != string(session.StatusQueued)
	if startNow || resolvedNow {
		status, err := device.startSession(ctx, id, resolvedNow)
		if err != nil {
			resp.Warning = remoteDeviceError(device, "the session was created but its start is not confirmed", err)
		} else {
			created["status"] = status
		}
	}
	s.jsonResponse(w, nethttp.StatusCreated, resp)
}

func (s *Server) prepareRemoteSessionRequest(req *CreateSessionRequest, project *storage.Project, device projectDevice) error {
	if strings.TrimSpace(req.DockerAgentID) != "" || metadataString(req.Metadata["docker_agent_id"]) != "" {
		return errors.New("a local Docker agent cannot run on another device")
	}
	switch strings.TrimSpace(req.Worktree) {
	case "", sessionWorktreeMain, sessionWorktreeNew:
	default:
		return errors.New("a worktree of a local session cannot be used on another device")
	}
	mode, err := normalizeSessionQueueMode(req.QueueMode)
	if err != nil {
		return err
	}
	req.QueueMode = mode
	applyLeadingSessionQueueDirective(req)
	req.ParentID, req.LinkType, req.TaskID = "", "", ""
	for _, key := range []string{"task_id", "task_ref", "parent_session_id"} {
		delete(req.Metadata, key)
	}
	setRemoteReasoningEffort(req, req.ReasoningEffort)
	req.Task = mapProjectFolder(req.Task, project.Folder, device.Folder)
	for i, img := range req.Images {
		if img.Path == "" {
			continue
		}
		inline, err := remoteImagePayload(session.ImageAttachment{Name: img.Name, MediaType: img.MediaType, Path: img.Path, SHA256: img.SHA256, Root: s.sessionManager.ImageRoot()})
		if err != nil {
			return errors.New("failed to read an attached image: " + err.Error())
		}
		req.Images[i] = inline
	}
	return nil
}

// planRemoteStart reports whether the session must be started right after creation. Locally the opened
// chat starts it. POST /start runs only serial queued sessions in the background, and queue_paused keeps
// the remote queue from starting the session before that call.
func planRemoteStart(req *CreateSessionRequest) bool {
	hasPrompt := strings.TrimSpace(req.Task) != "" || len(req.Images) > 0
	queued := req.QueueMode == sessionQueueModeSerial || (req.Queued && req.QueueMode != sessionQueueModeNow)
	if !hasPrompt || queued || req.QueueMode == sessionQueueModeAuto {
		return false
	}
	req.Queued, req.QueueMode, req.QueuePaused = true, sessionQueueModeSerial, true
	return true
}

// startSession starts a created session and returns its status. A session that queue_mode "auto" resolved
// to "now" is already "running" without a run, and POST /start rejects it. Moving it to the serial queue
// first keeps its read-only guard, which a new session created with another mode would lose.
func (d projectDevice) startSession(ctx context.Context, id string, resolvedNow bool) (string, error) {
	path := "/sessions/" + url.PathEscape(id)
	if resolvedNow {
		if err := d.call(ctx, remoteSessionWriteTimeout, nethttp.MethodPost, path+"/run-mode", sessionRunModeOverrideRequest{QueueMode: sessionQueueModeSerial}, nil); err != nil {
			return "", err
		}
	}
	var started struct {
		Status string `json:"status"`
	}
	err := d.call(ctx, remoteSessionWriteTimeout, nethttp.MethodPost, path+"/start", nil, &started)
	var statusErr *remoteStatusError
	if resolvedNow && errors.As(err, &statusErr) && (statusErr.Status == nethttp.StatusConflict || statusErr.Status == nethttp.StatusBadRequest) {
		// The remote queue got the session first: it is starting (409) or no longer queued (400).
		return string(session.StatusRunning), nil
	}
	return started.Status, err
}

// setRemoteReasoningEffort uses metadata because POST /sessions ignores the reasoning_effort field.
func setRemoteReasoningEffort(req *CreateSessionRequest, effort string) {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return
	}
	req.ReasoningEffort = effort
	if req.Metadata == nil {
		req.Metadata = map[string]interface{}{}
	}
	req.Metadata["reasoning_effort"] = effort
}

func remoteImagePayload(img session.ImageAttachment) (MessageImagePayload, error) {
	inline, err := img.Inline()
	if err != nil {
		return MessageImagePayload{}, err
	}
	return MessageImagePayload{Name: inline.Name, MediaType: inline.MediaType, DataBase64: inline.DataBase64, URL: inline.URL}, nil
}
