package http

import (
	"bytes"
	"encoding/json"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

const remoteTestProjectID = "local-project"

func newRemoteSessionsLocalServer(t *testing.T, deviceURLs map[string]string) *Server {
	t.Helper()
	server, store := newUnifiedAgentsTestServer(t)
	devices := []agentDevice{{ID: "self", Name: "Self", URL: "http://127.0.0.1:1", Current: true}}
	mapping := []map[string]string{{"device_id": "self", "folder": "/x"}, {"device_id": "unknown", "folder": "/x"}}
	for id, url := range deviceURLs {
		devices = append(devices, agentDevice{ID: id, Name: "Name " + id, URL: url})
		mapping = append(mapping, map[string]string{"device_id": id, "folder": "/remote/repo/"})
	}
	body, _ := json.Marshal(map[string]interface{}{"devices": devices})
	if rec := putAgentDevices(t, server, string(body)); rec.Code != stdhttp.StatusOK {
		t.Fatalf("put devices: %s", rec.Body.String())
	}
	setting, _ := json.Marshal(mapping)
	folder := "/a/repo"
	project := &storage.Project{ID: remoteTestProjectID, Name: "Repo", Folder: &folder, Settings: map[string]string{projectDeviceFoldersSettingKey: string(setting)}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.SaveProject(project); err != nil {
		t.Fatal(err)
	}
	return server
}

type remoteBrute struct {
	*Server
	URL      string
	provider *heldResponsesProvider
}

// newRemoteBrute runs a real second Brute, so the tests cover the HTTP API that remotes really have.
func newRemoteBrute(t *testing.T) *remoteBrute {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := config.DefaultConfig()
	cfg.DataPath, cfg.WorkDir = t.TempDir(), t.TempDir()
	provider := useHeldResponsesProvider(t, cfg)
	classifier := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		_, _ = io.WriteString(w, `{"answers":{"run_mode":{"type":"choice","choice":"read_only","confidence":0.95}}}`)
	}))
	t.Cleanup(classifier.Close)
	cfg.Providers["jev"] = config.Provider{APIKey: "jev-test-credential", BaseURL: classifier.URL}
	server := NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), session.NewManager(store), store, speechcache.New(0), 0)
	setLowDiskForTest(server, &atomic.Bool{})
	api := httptest.NewServer(server.router)
	t.Cleanup(api.Close)
	return &remoteBrute{Server: server, URL: api.URL, provider: provider}
}

// waitForRun accepts any assistant reply: on a nearly full disk the agent answers with a low disk notice
// instead of calling the model, which still proves that the run was started.
func (b *remoteBrute) waitForRun(t *testing.T, sessionID string) {
	t.Helper()
	b.provider.Release()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sess, err := b.sessionManager.Get(sessionID)
		if err == nil && sess.HasAssistantMessage() && sess.Status != session.StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the remote session did not run: %+v, %v", sess, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitForBackgroundRunDone(t, b.Server, sessionID)
}

func callJSON(t *testing.T, server *Server, method, path string, body, out interface{}) int {
	t.Helper()
	data, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(data)))
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("%s %s: status %d body %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Code
}

func createRemote(t *testing.T, server *Server, deviceID string, req CreateSessionRequest) (int, createRemoteSessionResponse, string) {
	t.Helper()
	var out struct {
		createRemoteSessionResponse
		Error string `json:"error"`
	}
	code := callJSON(t, server, stdhttp.MethodPost, "/projects/"+remoteTestProjectID+"/remote-sessions", createRemoteSessionRequest{DeviceID: deviceID, Session: req}, &out)
	return code, out.createRemoteSessionResponse, out.Error
}

func TestListProjectRemoteSessionsKeepsOnlineDevices(t *testing.T) {
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path == "/projects" {
			_, _ = io.WriteString(w, `[{"id":"other","folder":"/remote/repo-old"},{"id":"rp","folder":"/remote/repo"}]`)
			return
		}
		q := r.URL.Query()
		if r.URL.Path != "/sessions" || q.Get("project_id") != "rp" || q.Get("search") != "a b" || q.Get("include_metadata") != "true" || q.Get("metadata_keys") != "x,y" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = io.WriteString(w, `[{"id":"s1","future_field":7}]`)
	}))
	defer remote.Close()
	offline := httptest.NewServer(stdhttp.NotFoundHandler())
	offline.Close()
	server := newRemoteSessionsLocalServer(t, map[string]string{"on": remote.URL, "off": offline.URL})

	var out struct{ Devices []remoteProjectSessions }
	code := callJSON(t, server, stdhttp.MethodGet, "/projects/"+remoteTestProjectID+"/remote-sessions?search=a+b&include_metadata=true&metadata_keys=x,y", nil, &out)
	if code != stdhttp.StatusOK || len(out.Devices) != 2 {
		t.Fatalf("code = %d devices = %+v", code, out.Devices)
	}
	for _, device := range out.Devices {
		if device.DeviceID == "off" {
			if device.Online || device.Error == "" || device.Sessions == nil {
				t.Fatalf("offline = %+v", device)
			}
			continue
		}
		if !device.Online || device.RemoteProjectID != "rp" || len(device.Sessions) != 1 || !strings.Contains(string(device.Sessions[0]), "future_field") {
			t.Fatalf("online = %+v", device)
		}
	}
}

func TestCreateProjectRemoteSessionCreatesProjectAndStarts(t *testing.T) {
	for _, mode := range []string{"", sessionQueueModeNow, sessionQueueModeAuto} {
		t.Run("mode "+mode, func(t *testing.T) {
			remote := newRemoteBrute(t)
			server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
			code, out, errMsg := createRemote(t, server, "r", CreateSessionRequest{Task: "Read /a/repo/x.go, not /a/repo-old", QueueMode: mode, ParentID: "local-parent", TaskID: "local-task", ReasoningEffort: "high"})
			if code != stdhttp.StatusCreated || out.Warning != "" || out.Session["status"] != string(session.StatusRunning) {
				t.Fatalf("code = %d out = %+v error = %s", code, out, errMsg)
			}
			id := out.Session["id"].(string)
			remote.waitForRun(t, id)
			project, err := remote.store.GetProject(out.ProjectID)
			if err != nil || project.Name != "Repo" || comparableProjectFolder(*project.Folder) != "/remote/repo" {
				t.Fatalf("remote project = %+v, %v", project, err)
			}
			sess, err := remote.sessionManager.Get(id)
			if err != nil || sess.Messages[0].Content != "Read /remote/repo/x.go, not /a/repo-old" || *sess.ProjectID != out.ProjectID || sess.ParentID != nil || sessionReasoningEffort(sess) != "high" {
				t.Fatalf("remote session = %+v, %v", sess, err)
			}
			if readOnly, _ := sess.Metadata[session.RunModeReadOnlyKey].(bool); readOnly != (mode == sessionQueueModeAuto) {
				t.Fatalf("read-only guard = %v for mode %q", readOnly, mode)
			}
		})
	}
}

func TestCreateProjectRemoteSessionQueuedIsNotStarted(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	first, second := CreateSessionRequest{Task: "one", QueueMode: sessionQueueModeSerial, QueuePaused: true}, CreateSessionRequest{Task: "two", Queued: true}
	projects := map[string]bool{}
	for _, req := range []CreateSessionRequest{first, second} {
		code, out, errMsg := createRemote(t, server, "r", req)
		if code != stdhttp.StatusCreated || out.Session["status"] != string(session.StatusQueued) {
			t.Fatalf("code = %d out = %+v error = %s", code, out, errMsg)
		}
		projects[out.ProjectID] = true
	}
	if len(projects) != 1 {
		t.Fatalf("projects = %v", projects)
	}
	sessions, err := remote.sessionManager.List()
	if err != nil || len(sessions) != 2 {
		t.Fatalf("remote sessions = %d, %v", len(sessions), err)
	}
	for _, sess := range sessions {
		if sess.Status != session.StatusQueued || remote.activeSessionRunCount(sess.ID) != 0 {
			t.Fatalf("remote session started: %+v", sess)
		}
	}
}

func TestCreateProjectRemoteSessionErrors(t *testing.T) {
	remote := newRemoteBrute(t)
	offline := httptest.NewServer(stdhttp.NotFoundHandler())
	offline.Close()
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL, "off": offline.URL})
	for name, tc := range map[string]struct {
		device string
		req    CreateSessionRequest
		code   int
		text   string
	}{
		"unmapped":       {"unknown", CreateSessionRequest{Task: "x"}, 400, "no folder"},
		"docker agent":   {"r", CreateSessionRequest{Task: "x", DockerAgentID: "d"}, 400, "Docker"},
		"local worktree": {"r", CreateSessionRequest{Task: "x", Worktree: "session-1"}, 400, "worktree"},
		"offline":        {"off", CreateSessionRequest{Task: "x"}, 502, "Name off"},
		"unknown agent":  {"r", CreateSessionRequest{Task: "x", UnifiedAgentID: "ghost"}, 502, "ghost"},
		"unknown sub":    {"r", CreateSessionRequest{Task: "x", SubAgentID: "ghost"}, 502, "Sub-agent not found"},
	} {
		code, _, errMsg := createRemote(t, server, tc.device, tc.req)
		if code != tc.code || !strings.Contains(errMsg, tc.text) {
			t.Errorf("%s: code = %d error = %q", name, code, errMsg)
		}
	}
	if left, err := remote.sessionManager.List(); err != nil || len(left) != 0 {
		t.Fatalf("remote sessions left = %d, %v", len(left), err)
	}
}

func TestCreateProjectRemoteSessionReportsFailedStart(t *testing.T) {
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		switch r.URL.Path {
		case "/projects":
			_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
		case "/sessions":
			w.WriteHeader(stdhttp.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"s1","status":"queued"}`)
		default:
			w.WriteHeader(stdhttp.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"worktree broke"}`)
		}
	}))
	defer remote.Close()
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	code, out, _ := createRemote(t, server, "r", CreateSessionRequest{Task: "x"})
	if code != stdhttp.StatusCreated || out.Session["id"] != "s1" || !strings.Contains(out.Warning, "worktree broke") {
		t.Fatalf("code = %d out = %+v", code, out)
	}
}

func TestCreateProjectRemoteSessionAcceptsStartByRemoteQueue(t *testing.T) {
	var calls []string
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		switch r.URL.Path {
		case "/projects":
			_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
		case "/sessions":
			w.WriteHeader(stdhttp.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
		case "/sessions/s1/run-mode":
			calls = append(calls, "run-mode")
			_, _ = io.WriteString(w, `{}`)
		case "/sessions/s1/start":
			calls = append(calls, "start")
			w.WriteHeader(stdhttp.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"Session is busy"}`)
		}
	}))
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	code, out, _ := createRemote(t, server, "r", CreateSessionRequest{Task: "x", QueueMode: sessionQueueModeAuto})
	remote.Close()
	if code != stdhttp.StatusCreated || out.Warning != "" || out.Session["status"] != "running" || !slices.Equal(calls, []string{"run-mode", "start"}) {
		t.Fatalf("code = %d out = %+v calls = %v", code, out, calls)
	}
}

func TestMapProjectFolder(t *testing.T) {
	local := "/a/repo/"
	for in, want := range map[string]string{
		"/a/repo":                          `C:\r`,
		"see `/a/repo/x`, /a/repo.":        "see `C:\\r/x`, C:\\r.",
		"/a/repo-old /a/repo.git /a/repo2": "/a/repo-old /a/repo.git /a/repo2",
		"/home/a/repo ../a/repo":           "/home/a/repo ../a/repo",
		"/a/repo/a/repo":                   `C:\r/a/repo`,
	} {
		if got := mapProjectFolder(in, &local, `C:\r\`); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	if comparableProjectFolder(`C:\Work\Repo\`) != comparableProjectFolder("c:/work/repo") || comparableProjectFolder("/A") == comparableProjectFolder("/a") {
		t.Error("folder comparison is wrong")
	}
}

func skippedReason(out transferSessionsResponse, id string) string {
	i := slices.IndexFunc(out.Skipped, func(s skippedSession) bool { return s.SessionID == id })
	if i < 0 {
		return ""
	}
	return out.Skipped[i].Reason
}
