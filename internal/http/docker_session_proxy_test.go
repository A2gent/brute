package http

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	neturl "net/url"
	"strings"
	"testing"
	"time"
)

func TestHandleGetSessionProxiesDockerChildSession(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path != "/sessions/docker-child" {
			t.Fatalf("unexpected child path %q", r.URL.Path)
		}
		if r.URL.Query().Get("include_metadata") != "true" {
			t.Fatalf("expected parent proxy to request metadata, got query %q", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":         "docker-child",
			"agent_id":   "build",
			"title":      "Docker child transcript",
			"status":     "completed",
			"created_at": now,
			"updated_at": now,
			"messages": []map[string]interface{}{
				{"role": "user", "content": "inspect this", "timestamp": now},
				{"role": "assistant", "content": "inspection complete", "timestamp": now},
			},
			"metadata": map[string]interface{}{
				"parent_session_id": "parent-session",
			},
		})
	}))
	defer child.Close()
	stubDockerPS(t, child.URL, "agent-dev-architecture-planner")

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/docker-child", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.ID != "docker-child" || resp.ParentID != "parent-session" {
		t.Fatalf("unexpected session identity: id=%q parent=%q", resp.ID, resp.ParentID)
	}
	if len(resp.Messages) != 2 || resp.Messages[1].Content != "inspection complete" {
		t.Fatalf("expected proxied transcript, got %+v", resp.Messages)
	}
	if resp.Metadata["proxied_from_docker_agent"] != true {
		t.Fatalf("expected docker proxy metadata, got %+v", resp.Metadata)
	}
	if resp.Metadata["docker_agent_name"] != "agent-dev-architecture-planner" {
		t.Fatalf("expected docker agent name metadata, got %+v", resp.Metadata)
	}
}

func TestHandleGetSessionDockerProxyPreservesParentIDForSummary(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Query().Get("include_messages") != "false" {
			t.Fatalf("expected summary proxy request, got query %q", r.URL.RawQuery)
		}
		if r.URL.Query().Get("include_metadata") != "true" {
			t.Fatalf("expected internal metadata request, got query %q", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":         "docker-child",
			"agent_id":   "build",
			"title":      "Docker child transcript",
			"status":     "running",
			"created_at": now,
			"updated_at": now,
			"metadata": map[string]interface{}{
				"parent_session_id": "parent-session",
			},
		})
	}))
	defer child.Close()
	stubDockerPS(t, child.URL, "agent-dev-architecture-planner")

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/docker-child?include_messages=false&include_metadata=false", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.ParentID != "parent-session" {
		t.Fatalf("expected parent id to survive metadata stripping, got %q", resp.ParentID)
	}
	if resp.Messages != nil {
		t.Fatalf("expected messages to be stripped for summary response, got %+v", resp.Messages)
	}
	if resp.Metadata != nil {
		t.Fatalf("expected metadata to be stripped for summary response, got %+v", resp.Metadata)
	}
}

func stubDockerPS(t *testing.T, apiURL string, containerName string) {
	t.Helper()
	parsed, err := neturl.Parse(apiURL)
	if err != nil {
		t.Fatalf("failed to parse api url: %v", err)
	}
	port := parsed.Port()
	if port == "" {
		t.Fatalf("test api url has no port: %s", apiURL)
	}

	oldRunCommand := runCommand
	runCommand = func(ctx context.Context, command string, args ...string) (string, error) {
		if command != "docker" || len(args) < 1 || args[0] != "ps" {
			return "", fmt.Errorf("unexpected command: %s %s", command, strings.Join(args, " "))
		}
		return fmt.Sprintf(
			`{"ID":"container-1","Image":"a2gent-brute:latest","Command":"","CreatedAt":"","RunningFor":"","Ports":"0.0.0.0:%s->8080/tcp","Status":"Up 1 minute","State":"running","Names":%q,"Labels":"%s=%s"}`,
			port,
			containerName,
			localAgentManagerLabelKey,
			localAgentManagerLabelValue,
		), nil
	}
	t.Cleanup(func() {
		runCommand = oldRunCommand
	})
}

func TestDockerChildSessionRemainsOpenableAfterParentSave(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":         "docker-child",
			"agent_id":   "build",
			"title":      "Docker child transcript",
			"status":     "completed",
			"created_at": now,
			"updated_at": now,
			"messages":   []interface{}{},
			"metadata": map[string]interface{}{
				"parent_session_id": "parent-session",
			},
		})
	}))
	defer child.Close()

	parent, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("failed to create parent session: %v", err)
	}
	agent := &LocalDockerAgent{ID: "host-reviewer", Name: "host-reviewer", Runtime: "host", APIURL: child.URL}
	server.recordDockerDelegationChildSession(parent.ID, agent, "docker-child", nil)

	// The agent loop saves its original session object after the delegated tool finishes.
	if err := server.sessionManager.Save(parent); err != nil {
		t.Fatalf("failed to save parent session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/docker-child", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected child session to remain openable, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode proxied session: %v", err)
	}
	if resp.ID != "docker-child" {
		t.Fatalf("expected docker child session, got %q", resp.ID)
	}
}

func TestHandleGetSessionFindsChildWithoutParentMetadata(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id":         "lost-mapping-child",
			"agent_id":   "build",
			"status":     "running",
			"created_at": now,
			"updated_at": now,
			"messages":   []interface{}{},
		})
	}))
	defer child.Close()

	parent, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("failed to create parent session: %v", err)
	}
	agent := &LocalDockerAgent{ID: "reviewer", Name: "reviewer", Runtime: "host", APIURL: child.URL}
	server.recordDockerDelegationChildSession(parent.ID, agent, "lost-mapping-child", nil)

	parent.Metadata = nil
	if err := server.sessionManager.Save(parent); err != nil {
		t.Fatalf("failed to save parent session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/lost-mapping-child", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected child session to be found via in-memory owner, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDockerChildSessionSubResourcesAreProxied(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		switch r.URL.Path {
		case "/sessions/docker-child":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": "docker-child", "agent_id": "build", "status": "running",
				"created_at": now, "updated_at": now,
			})
		case "/sessions/docker-child/queue":
			w.Header().Set("Access-Control-Allow-Origin", "*")
			_, _ = w.Write([]byte(`{"messages":[]}`))
		case "/sessions/docker-child/approval":
			_, _ = w.Write([]byte(`{"approval":null}`))
		case "/sessions/docker-child/events":
			if r.URL.Query().Get("after_updated_at") != "x" {
				t.Fatalf("query not forwarded: %q", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: done\ndata: {\"type\":\"done\"}\n\n"))
		default:
			stdhttp.NotFound(w, r)
		}
	}))
	defer child.Close()
	stubDockerPS(t, child.URL, "agent-dev-architecture-planner")

	for suffix, want := range map[string]string{
		"/queue":                     `"messages"`,
		"/approval":                  `"approval"`,
		"/events?after_updated_at=x": "event: done",
	} {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodGet, "/sessions/docker-child"+suffix, nil))
		if rec.Code != stdhttp.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: got %d %q", suffix, rec.Code, rec.Body.String())
		}
		if vals := rec.Header().Values("Access-Control-Allow-Origin"); len(vals) > 1 {
			t.Fatalf("%s: duplicated CORS header %v", suffix, vals)
		}
	}

	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodGet, "/sessions/unknown-session/queue", nil))
	if rec.Code != stdhttp.StatusNotFound {
		t.Fatalf("expected 404 for unknown session, got %d", rec.Code)
	}
}

func TestDockerChildSessionQueueMutationsAreProxied(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	type forwardedRequest struct {
		method string
		path   string
		body   string
	}
	var forwarded []forwardedRequest
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.Method == stdhttp.MethodGet && r.URL.Path == "/sessions/docker-child" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": "docker-child", "agent_id": "build", "status": "running",
				"created_at": now, "updated_at": now,
			})
			return
		}
		if r.URL.Path == "/sessions/unknown-session" {
			stdhttp.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		forwarded = append(forwarded, forwardedRequest{method: r.Method, path: r.URL.Path, body: string(body)})
		_, _ = w.Write([]byte(`{"status":"ok","messages":[{"content":"remote response"}]}`))
	}))
	defer child.Close()
	stubDockerPS(t, child.URL, "agent-dev-architecture-planner")

	const queueBody = `{"message":"hey","images":[]}`
	cases := []struct {
		method string
		path   string
		body   string
	}{
		{method: stdhttp.MethodPost, path: "/sessions/docker-child/queue", body: queueBody},
		{method: stdhttp.MethodDelete, path: "/sessions/docker-child/queue/remote-message"},
		{method: stdhttp.MethodPost, path: "/sessions/docker-child/queue/remote-message/steer"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			server.router.ServeHTTP(rec, req)
			if rec.Code != stdhttp.StatusOK || !strings.Contains(rec.Body.String(), "remote response") {
				t.Fatalf("expected successful proxied response, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	if len(forwarded) != len(cases) {
		t.Fatalf("expected %d forwarded mutations, got %+v", len(cases), forwarded)
	}
	for i, tc := range cases {
		got := forwarded[i]
		if got.method != tc.method || got.path != tc.path || got.body != tc.body {
			t.Fatalf("mutation %d forwarded incorrectly: got %+v, want method=%s path=%s body=%q", i, got, tc.method, tc.path, tc.body)
		}
	}

	unknownCases := []struct {
		method string
		path   string
		body   string
	}{
		{method: stdhttp.MethodPost, path: "/sessions/unknown-session/queue", body: queueBody},
		{method: stdhttp.MethodDelete, path: "/sessions/unknown-session/queue/remote-message"},
		{method: stdhttp.MethodPost, path: "/sessions/unknown-session/queue/remote-message/steer"},
	}
	for _, tc := range unknownCases {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != stdhttp.StatusNotFound {
			t.Fatalf("expected 404 for unknown session %s %s, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestDockerChildSessionQueueMutationsFailWhenOwnerUnavailable(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.Method == stdhttp.MethodGet && r.URL.Path == "/sessions/docker-child" {
			w.WriteHeader(stdhttp.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(stdhttp.StatusAccepted)
	}))
	defer child.Close()
	stubDockerPS(t, child.URL, "agent-dev-architecture-planner")

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{method: stdhttp.MethodPost, path: "/sessions/docker-child/queue", body: `{"message":"hey","images":[]}`},
		{method: stdhttp.MethodDelete, path: "/sessions/docker-child/queue/remote-message"},
		{method: stdhttp.MethodPost, path: "/sessions/docker-child/queue/remote-message/steer"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != stdhttp.StatusNotFound {
			t.Fatalf("expected 404 when owner is unavailable for %s %s, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
