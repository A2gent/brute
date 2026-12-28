package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	nethttp "net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/A2gent/brute/internal/storage"
)

const (
	projectDeviceFoldersSettingKey = "A2GENT_PROJECT_DEVICE_FOLDERS"
	remoteProjectReadTimeout       = 5 * time.Second
	// Creating or starting a session may classify the task or set up a worktree first.
	remoteSessionWriteTimeout  = 2 * time.Minute
	remoteResponseMaxBodyBytes = 64 << 20
)

// Serializes lookup and creation per device, so parallel requests do not create duplicate remote projects.
var remoteProjectEnsureLocks sync.Map

type projectDevice struct {
	agentDevice
	Folder string
}

type remoteStatusError struct {
	Status  int
	Message string
}

func (e *remoteStatusError) Error() string { return e.Message }

// remoteRequestNotApplied reports an error that proves the remote did not perform the request.
func remoteRequestNotApplied(err error) bool {
	var statusErr *remoteStatusError
	if errors.As(err, &statusErr) {
		return statusErr.Status < 500 && statusErr.Status != nethttp.StatusRequestTimeout
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// remoteAgentMissing reports that the remote rejected the create because it has no such unified agent.
func remoteAgentMissing(err error) bool {
	var statusErr *remoteStatusError
	return errors.As(err, &statusErr) && statusErr.Status == nethttp.StatusBadRequest && strings.HasPrefix(statusErr.Message, "Unified agent not found")
}

func remoteDeviceError(device projectDevice, action string, err error) string {
	return fmt.Sprintf("Device %q: %s: %s", device.Name, action, err.Error())
}

// projectDevices returns the project's mapped devices that are known and not this machine.
func (s *Server) projectDevices(project *storage.Project) []projectDevice {
	var folders []struct {
		DeviceID string `json:"device_id"`
		Folder   string `json:"folder"`
	}
	if json.Unmarshal([]byte(project.Settings[projectDeviceFoldersSettingKey]), &folders) != nil {
		return nil
	}
	known := map[string]agentDevice{}
	for _, device := range s.remoteAgentDevices() {
		if device.ID != "" {
			known[device.ID] = device
		}
	}
	out := make([]projectDevice, 0, len(folders))
	for _, entry := range folders {
		id, folder := strings.TrimSpace(entry.DeviceID), strings.TrimSpace(entry.Folder)
		device, ok := known[id]
		if !ok || folder == "" {
			continue
		}
		delete(known, id)
		out = append(out, projectDevice{agentDevice: device, Folder: folder})
	}
	return out
}

func (s *Server) findProjectDevice(project *storage.Project, deviceID string) (projectDevice, bool) {
	deviceID = strings.TrimSpace(deviceID)
	for _, device := range s.projectDevices(project) {
		if device.ID == deviceID {
			return device, true
		}
	}
	return projectDevice{}, false
}

func (d projectDevice) call(ctx context.Context, timeout time.Duration, method, path string, payload, out interface{}) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := nethttp.NewRequestWithContext(ctx, method, d.URL+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &nethttp.Client{CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, remoteResponseMaxBodyBytes+1))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiError struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &apiError)
		return &remoteStatusError{Status: resp.StatusCode, Message: firstNonEmptyLocalAgentString(strings.TrimSpace(apiError.Error), "HTTP "+resp.Status)}
	}
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}
	if len(data) > remoteResponseMaxBodyBytes {
		return errors.New("response is too large")
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("invalid response: %w", err)
	}
	return nil
}

func (d projectDevice) findProjectID(ctx context.Context) (string, error) {
	var projects []struct {
		ID     string  `json:"id"`
		Folder *string `json:"folder"`
	}
	if err := d.call(ctx, remoteProjectReadTimeout, nethttp.MethodGet, "/projects", nil, &projects); err != nil {
		return "", err
	}
	want := comparableProjectFolder(d.Folder)
	for _, project := range projects {
		if project.Folder != nil && comparableProjectFolder(*project.Folder) == want {
			return project.ID, nil
		}
	}
	return "", nil
}

func (d projectDevice) ensureProject(ctx context.Context, name string) (string, error) {
	lock, _ := remoteProjectEnsureLocks.LoadOrStore(d.URL, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	id, err := d.findProjectID(ctx)
	if err != nil || id != "" {
		return id, err
	}
	var created ProjectResponse
	if err := d.call(ctx, remoteProjectReadTimeout, nethttp.MethodPost, "/projects", CreateProjectRequest{Name: name, Folder: &d.Folder}, &created); err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", errors.New("created project has no id")
	}
	return created.ID, nil
}

// createSession returns the raw response so fields unknown to this version survive.
func (d projectDevice) createSession(ctx context.Context, req CreateSessionRequest) (string, map[string]interface{}, error) {
	// Remotes keep the half-created session when they reject its sub-agent and may later run it
	// with the default agent, so check before creating.
	if id := strings.TrimSpace(req.SubAgentID); id != "" {
		var agent SubAgentResponse
		if err := d.call(ctx, remoteProjectReadTimeout, nethttp.MethodGet, "/sub-agents/"+url.PathEscape(id), nil, &agent); err != nil {
			return "", nil, &remoteStatusError{Message: err.Error()}
		}
		if !agentVisibleInProjectSession(agent.ProjectID, req.ProjectID) {
			return "", nil, &remoteStatusError{Message: "Sub-agent belongs to another project: " + id}
		}
	}
	var created map[string]interface{}
	if err := d.call(ctx, remoteSessionWriteTimeout, nethttp.MethodPost, "/sessions", req, &created); err != nil {
		return "", nil, err
	}
	id, _ := created["id"].(string)
	if id == "" {
		return "", nil, errors.New("created session has no id")
	}
	return id, created, nil
}

func trimProjectFolder(folder string) string {
	folder = strings.TrimSpace(folder)
	if trimmed := strings.TrimRight(folder, `/\`); trimmed != "" {
		return trimmed
	}
	return folder
}

func comparableProjectFolder(folder string) string {
	folder = trimProjectFolder(folder)
	if strings.HasPrefix(folder, `\\`) || (len(folder) >= 2 && folder[1] == ':') {
		return strings.ToLower(strings.ReplaceAll(folder, `\`, "/"))
	}
	return folder
}

// mapProjectFolder replaces the local project folder in text, leaving longer paths such as "/a/repo-old" alone.
func mapProjectFolder(text string, localFolder *string, remoteFolder string) string {
	if localFolder == nil {
		return text
	}
	local := trimProjectFolder(*localFolder)
	if strings.Trim(local, `/\`) == "" {
		return text
	}
	remote := trimProjectFolder(remoteFolder)
	var out strings.Builder
	rest, before := text, ""
	for {
		i := strings.Index(rest, local)
		if i < 0 {
			out.WriteString(rest)
			return out.String()
		}
		end := i + len(local)
		out.WriteString(rest[:i])
		if pathStartsAt(before+rest[:i]) && pathEndsAt(rest[end:]) {
			out.WriteString(remote)
		} else {
			out.WriteString(local)
		}
		before, rest = local, rest[end:]
	}
}

func isPathNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

func pathStartsAt(before string) bool {
	r, size := utf8.DecodeLastRuneInString(before)
	return size == 0 || !(isPathNameRune(r) || strings.ContainsRune(`./\~`, r))
}

func pathEndsAt(after string) bool {
	// A dot ends a sentence unless a name follows it, as in "/a/repo.git".
	r, size := utf8.DecodeRuneInString(strings.TrimLeft(after, "."))
	return size == 0 || !isPathNameRune(r)
}
