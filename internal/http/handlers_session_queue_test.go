package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func TestPauseAndResumeQueuedSessions(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()

	sessionManager := session.NewManager(store)
	server := NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), sessionManager, store, speechcache.New(0), 0)
	api := httptest.NewServer(server.router)
	defer api.Close()

	sess, err := sessionManager.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued session: %v", err)
	}
	sess.AddUserMessage("wait in queue")
	if err := sessionManager.Save(sess); err != nil {
		t.Fatalf("save queued session: %v", err)
	}

	pauseBody, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{sess.ID}})
	pauseResp, err := api.Client().Post(api.URL+"/sessions/queue/pause", "application/json", bytes.NewReader(pauseBody))
	if err != nil {
		t.Fatalf("pause queued session: %v", err)
	}
	defer pauseResp.Body.Close()
	if pauseResp.StatusCode != http.StatusOK {
		t.Fatalf("pause status = %d, want %d", pauseResp.StatusCode, http.StatusOK)
	}
	var pauseResult QueueSessionsMutationResponse
	if err := json.NewDecoder(pauseResp.Body).Decode(&pauseResult); err != nil {
		t.Fatalf("decode pause response: %v", err)
	}
	if len(pauseResult.Updated) != 1 || pauseResult.Updated[0] != sess.ID {
		t.Fatalf("pause updated = %#v, want [%s]", pauseResult.Updated, sess.ID)
	}

	fresh, err := sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if !sessionIsQueuePaused(fresh) {
		t.Fatalf("expected session to be queue-paused")
	}

	resumeBody, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{sess.ID, "missing"}})
	resumeResp, err := api.Client().Post(api.URL+"/sessions/queue/resume", "application/json", bytes.NewReader(resumeBody))
	if err != nil {
		t.Fatalf("resume queued session: %v", err)
	}
	defer resumeResp.Body.Close()
	if resumeResp.StatusCode != http.StatusOK {
		t.Fatalf("resume status = %d, want %d", resumeResp.StatusCode, http.StatusOK)
	}
	var resumeResult QueueSessionsMutationResponse
	if err := json.NewDecoder(resumeResp.Body).Decode(&resumeResult); err != nil {
		t.Fatalf("decode resume response: %v", err)
	}
	if len(resumeResult.Updated) != 1 || resumeResult.Updated[0] != sess.ID {
		t.Fatalf("resume updated = %#v, want [%s]", resumeResult.Updated, sess.ID)
	}
	if len(resumeResult.Skipped) != 1 || resumeResult.Skipped[0] != "missing" {
		t.Fatalf("resume skipped = %#v, want [missing]", resumeResult.Skipped)
	}

	fresh, err = sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session after resume: %v", err)
	}
	if sessionIsQueuePaused(fresh) {
		t.Fatalf("expected session to be unpaused")
	}
}

func TestPauseQueuedSessionsRejectsEmptyPayload(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()

	sessionManager := session.NewManager(store)
	server := NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), sessionManager, store, speechcache.New(0), 0)
	api := httptest.NewServer(server.router)
	defer api.Close()

	body, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{}})
	resp, err := api.Client().Post(api.URL+"/sessions/queue/pause", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("pause request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
}

func TestStartQueuedSessionClearsQueuePause(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()

	sessionManager := session.NewManager(store)
	server := NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), sessionManager, store, speechcache.New(0), 0)

	sess, err := sessionManager.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued session: %v", err)
	}
	sess.Metadata = map[string]interface{}{
		sessionQueuePausedKey: true,
	}
	if err := sessionManager.Save(sess); err != nil {
		t.Fatalf("save queued session: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/sessions/"+sess.ID+"/start", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}

	fresh, err := sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if sessionIsQueuePaused(fresh) {
		t.Fatalf("manual start should clear queue pause metadata")
	}
}

func TestQueuedSessionDefersLLMAssignmentUntilManualStart(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	server.config.ActiveProvider = string(config.ProviderGoogle)
	server.config.Providers[string(config.ProviderGoogle)] = config.Provider{
		Name:  string(config.ProviderGoogle),
		Model: "gemini-4-neon-high",
	}
	server.config.Providers[string(config.ProviderCursor)] = config.Provider{
		Name:  string(config.ProviderCursor),
		Model: "composer-2.5",
	}

	body, err := json.Marshal(CreateSessionRequest{
		AgentID:     "build",
		Provider:    string(config.ProviderGoogle),
		Model:       "gemini-4-neon-high",
		Queued:      true,
		QueuePaused: true,
	})
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	createRec := httptest.NewRecorder()
	server.handleCreateSession(createRec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created CreateSessionResponse
	if err := json.NewDecoder(createRec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Status != string(session.StatusQueued) {
		t.Fatalf("status = %q, want queued", created.Status)
	}
	if created.Provider != "" || created.Model != "" {
		t.Fatalf("queued create response assigned provider/model = %q/%q, want empty", created.Provider, created.Model)
	}

	stored, err := server.sessionManager.Get(created.ID)
	if err != nil {
		t.Fatalf("load queued session: %v", err)
	}
	detail := server.sessionToResponse(stored)
	if detail.Provider != "" || detail.Model != "" || detail.ModelContextWindow != 0 {
		t.Fatalf("queued session response = provider:%q model:%q window:%d, want empty/0", detail.Provider, detail.Model, detail.ModelContextWindow)
	}

	server.config.ActiveProvider = string(config.ProviderCursor)

	startRec := httptest.NewRecorder()
	server.router.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/sessions/"+created.ID+"/start", nil))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", startRec.Code, startRec.Body.String())
	}
	var started SessionResponse
	if err := json.NewDecoder(startRec.Body).Decode(&started); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if started.Status != string(session.StatusRunning) {
		t.Fatalf("started status = %q, want running", started.Status)
	}
	if started.Provider != string(config.ProviderCursor) || started.Model != "composer-2.5" {
		t.Fatalf("started provider/model = %q/%q, want cursor/composer-2.5", started.Provider, started.Model)
	}
}

func TestQueuedSubAgentSessionAssignsSubAgentLLMOnStart(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	server.config.ActiveProvider = string(config.ProviderGoogle)
	if err := store.SaveSubAgent(&storage.SubAgent{
		ID:       "sub-1",
		Name:     "Specialist",
		Provider: string(config.ProviderCursor),
		Model:    "composer-2.5",
	}); err != nil {
		t.Fatalf("save sub-agent: %v", err)
	}

	body, _ := json.Marshal(CreateSessionRequest{
		AgentID:    "build",
		SubAgentID: "sub-1",
		Queued:     true,
	})
	createRec := httptest.NewRecorder()
	server.handleCreateSession(createRec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created CreateSessionResponse
	if err := json.NewDecoder(createRec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Provider != "" || created.Model != "" {
		t.Fatalf("queued sub-agent session assigned provider/model = %q/%q, want empty", created.Provider, created.Model)
	}

	startRec := httptest.NewRecorder()
	server.router.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/sessions/"+created.ID+"/start", nil))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", startRec.Code, startRec.Body.String())
	}
	var started SessionResponse
	if err := json.NewDecoder(startRec.Body).Decode(&started); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if started.Provider != string(config.ProviderCursor) || started.Model != "composer-2.5" {
		t.Fatalf("started provider/model = %q/%q, want cursor/composer-2.5", started.Provider, started.Model)
	}
}

func TestQueuedSubAgentWithoutProviderDoesNotPairForeignModelOnStart(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	server.config.ActiveProvider = string(config.ProviderCursor)
	server.config.Providers[string(config.ProviderCursor)] = config.Provider{
		Name:  string(config.ProviderCursor),
		Model: "composer-2.5",
	}
	if err := store.SaveSubAgent(&storage.SubAgent{
		ID:    "sub-model-only",
		Name:  "ModelOnly",
		Model: "stale-other-model",
	}); err != nil {
		t.Fatalf("save sub-agent: %v", err)
	}

	body, _ := json.Marshal(CreateSessionRequest{
		AgentID:    "build",
		SubAgentID: "sub-model-only",
		Queued:     true,
	})
	createRec := httptest.NewRecorder()
	server.handleCreateSession(createRec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created CreateSessionResponse
	if err := json.NewDecoder(createRec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}

	startRec := httptest.NewRecorder()
	server.router.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/sessions/"+created.ID+"/start", nil))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", startRec.Code, startRec.Body.String())
	}
	var started SessionResponse
	if err := json.NewDecoder(startRec.Body).Decode(&started); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if started.Provider != string(config.ProviderCursor) || started.Model != "composer-2.5" {
		t.Fatalf("started provider/model = %q/%q, want cursor/composer-2.5", started.Provider, started.Model)
	}
}

func TestProviderTransitionRejectsQueuedSession(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	sess, err := server.sessionManager.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued session: %v", err)
	}

	body := bytes.NewReader([]byte(`{"provider":"openai","model":"gpt-5.4"}`))
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/sessions/"+sess.ID+"/provider", body))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
}

func TestSerialQueueAssignsCurrentActiveLLMWhenSessionStarts(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.Error(w, "wrong path", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"done\"}]}],\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer provider.Close()

	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("create sqlite store: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()
	cfg.ActiveProvider = string(config.ProviderGoogle)
	cfg.LLMRetries = 1
	cfg.Providers[string(config.ProviderGoogle)] = config.Provider{
		Name:  string(config.ProviderGoogle),
		Model: "gemini-4-neon-high",
	}
	cfg.Providers[string(config.ProviderOpenAI)] = config.Provider{
		APIKey:  "test-key",
		BaseURL: provider.URL + "/v1",
		Model:   "test-model",
	}

	sessionManager := session.NewManager(store)
	server := NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), sessionManager, store, speechcache.New(0), 0)
	api := httptest.NewServer(server.router)
	defer api.Close()

	createBody, _ := json.Marshal(CreateSessionRequest{
		AgentID:     "build",
		Task:        "run later",
		Provider:    string(config.ProviderGoogle),
		Model:       "gemini-4-neon-high",
		Queued:      true,
		QueueMode:   sessionQueueModeSerial,
		QueuePaused: true,
	})
	createResp, err := api.Client().Post(api.URL+"/sessions", "application/json", bytes.NewReader(createBody))
	if err != nil {
		t.Fatalf("create queued session: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want 201", createResp.StatusCode)
	}
	var created CreateSessionResponse
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Provider != "" || created.Model != "" {
		t.Fatalf("queued create provider/model = %q/%q, want empty", created.Provider, created.Model)
	}

	server.config.ActiveProvider = string(config.ProviderOpenAI)

	resumeBody, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{created.ID}})
	resumeResp, err := api.Client().Post(api.URL+"/sessions/queue/resume", "application/json", bytes.NewReader(resumeBody))
	if err != nil {
		t.Fatalf("resume queued session: %v", err)
	}
	defer resumeResp.Body.Close()
	if resumeResp.StatusCode != http.StatusOK {
		t.Fatalf("resume status = %d, want 200", resumeResp.StatusCode)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		fresh, err := sessionManager.Get(created.ID)
		if err == nil && fresh.Status == session.StatusCompleted {
			gotProvider, gotModel := sessionProviderAndModel(fresh)
			if gotProvider != string(config.ProviderOpenAI) || gotModel != "test-model" {
				t.Fatalf("completed provider/model = %q/%q, want openai/test-model", gotProvider, gotModel)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("queued session did not complete in time")
}
