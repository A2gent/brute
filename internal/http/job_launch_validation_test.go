package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/storage"
)

func stubAntigravityModels(t *testing.T, models []string, err error) {
	t.Helper()
	previous := listAntigravityModels
	antigravityModelCatalog.reset()
	listAntigravityModels = func(context.Context, string) ([]string, error) { return models, err }
	t.Cleanup(func() {
		listAntigravityModels = previous
		antigravityModelCatalog.reset()
	})
}

func useAntigravityAsActiveProvider(server *Server) {
	google := server.config.Providers[string(config.ProviderGoogle)]
	google.AuthMode = config.GoogleAuthModeAntigravity
	server.config.Providers[string(config.ProviderGoogle)] = google
	server.config.ActiveProvider = string(config.ProviderGoogle)
}

func saveHostAgentDefinition(t *testing.T, store *storage.SQLiteStore, id string) {
	t.Helper()
	now := time.Now()
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{
		ID:             id,
		Name:           id,
		Runtime:        agentdef.RuntimeHost,
		DefinitionYAML: "version: \"1\"\nagent:\n  id: " + id + "\n  name: " + id + "\nruntime:\n  type: host\n",
		CreatedAt:      now,
		UpdatedAt:      now,
	}); err != nil {
		t.Fatalf("save agent definition: %v", err)
	}
}

func TestCreateJobRejectsMissingAgent(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	body := `{"name":"Producer","schedule_text":"hourly","schedule_cron":"0 * * * *","task_prompt":"tick","unified_agent_id":"rebel-producer","run_target":"agent","enabled":true}`
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["field"] != jobConfigFieldAgent || !strings.Contains(resp["error"], `"rebel-producer"`) {
		t.Fatalf("response = %v, want field %q naming the agent", resp, jobConfigFieldAgent)
	}
}

func TestJobWithRenamedAgentShowsConfigErrorAndDoesNotLaunch(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	saveHostAgentDefinition(t, store, "director")

	job := &storage.RecurringJob{ID: "job-renamed", Name: "producer loop", ScheduleCron: "0 * * * *", TaskPrompt: "tick", UnifiedAgentID: "director", QueueSerial: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if resp := server.jobToResponse(job); resp.ConfigError != nil {
		t.Fatalf("existing agent reported config error: %+v", resp.ConfigError)
	}

	job.UnifiedAgentID = "rebel-producer"
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("save job: %v", err)
	}
	resp := server.jobToResponse(job)
	if resp.ConfigError == nil || resp.ConfigError.Field != jobConfigFieldAgent {
		t.Fatalf("config error = %+v, want field %q", resp.ConfigError, jobConfigFieldAgent)
	}

	prepared, err := server.prepareJobExecution(job, nil, nil)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if prepared.sess != nil {
		t.Fatalf("session %s created for a loop whose agent is missing", prepared.sess.ID)
	}
	if prepared.exec.Status != "failed" || !strings.Contains(prepared.exec.Error, jobConfigFieldAgent) {
		t.Fatalf("execution = %s %q, want failed naming %q", prepared.exec.Status, prepared.exec.Error, jobConfigFieldAgent)
	}
}

func TestJobLaunchValidationRejectsUnknownAntigravityModel(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	useAntigravityAsActiveProvider(server)
	stubAntigravityModels(t, []string{"gemini-4-hydrogen-medium", "claude-opus-5-5-medium"}, nil)

	job := &storage.RecurringJob{ID: "job-model", LLMModel: "claude-opus-9-9-medium"}
	cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch)
	if cfgErr == nil || cfgErr.Field != jobConfigFieldModel || !strings.Contains(cfgErr.Message, "claude-opus-9-9-medium") {
		t.Fatalf("config error = %+v, want field %q naming the model", cfgErr, jobConfigFieldModel)
	}

	job.LLMModel = "claude-opus-5-5-medium"
	if cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch); cfgErr != nil {
		t.Fatalf("known model rejected: %+v", cfgErr)
	}
}

func TestJobLaunchValidationKeepsModelWhenCatalogUnavailable(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	useAntigravityAsActiveProvider(server)
	stubAntigravityModels(t, nil, errors.New("offline"))

	job := &storage.RecurringJob{ID: "job-offline", LLMModel: "claude-opus-5-5-medium"}
	if cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch); cfgErr != nil {
		t.Fatalf("model rejected without a live catalog: %+v", cfgErr)
	}
}

func TestJobLaunchValidationRejectsInvalidAgentEffort(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	now := time.Now()
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{
		ID:             "effort-agent",
		Name:           "effort-agent",
		Runtime:        agentdef.RuntimeHost,
		DefinitionYAML: "version: \"1\"\nagent:\n  id: effort-agent\n  name: effort-agent\nruntime:\n  type: host\nllm:\n  reasoning_effort: turbo\n",
		CreatedAt:      now,
		UpdatedAt:      now,
	}); err != nil {
		t.Fatalf("save agent definition: %v", err)
	}

	cfgErr := server.validateJobLaunchConfig(context.Background(), &storage.RecurringJob{ID: "job-effort", UnifiedAgentID: "effort-agent"}, jobModelCatalogFetch)
	if cfgErr == nil || cfgErr.Field != jobConfigFieldAgentEffort {
		t.Fatalf("config error = %+v, want field %q", cfgErr, jobConfigFieldAgentEffort)
	}
}

func TestRunJobNowRejectsMissingAgent(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	job := &storage.RecurringJob{ID: "job-run-now", Name: "programmer", ScheduleCron: "0 * * * *", TaskPrompt: "tick", UnifiedAgentID: "rebel-programmer", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("save job: %v", err)
	}

	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs/job-run-now/run", nil))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), jobConfigFieldAgent) {
		t.Fatalf("status = %d body = %s, want 422 naming %q", rec.Code, rec.Body.String(), jobConfigFieldAgent)
	}
	sessions, err := store.ListSessionsByJob(job.ID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("run now created %d session(s) for a missing agent", len(sessions))
	}
}

func TestJobLaunchValidationIgnoresLoopProviderForAgents(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	now := time.Now()
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{
		ID:             "dmr-agent",
		Name:           "dmr-agent",
		Runtime:        agentdef.RuntimeDocker,
		DefinitionYAML: "version: \"1\"\nagent:\n  id: dmr-agent\n  name: dmr-agent\nllm:\n  provider: dmr\n  model: ai/qwen3\n",
		CreatedAt:      now,
		UpdatedAt:      now,
	}); err != nil {
		t.Fatalf("save agent definition: %v", err)
	}

	job := &storage.RecurringJob{ID: "job-dmr", UnifiedAgentID: "dmr-agent", LLMProvider: "no-such-provider"}
	if cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch); cfgErr != nil {
		t.Fatalf("working agent blocked by unused config: %+v", cfgErr)
	}

	job.UnifiedAgentID = ""
	if cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch); cfgErr == nil || cfgErr.Field != jobConfigFieldProvider {
		t.Fatalf("config error = %+v, want field %q", cfgErr, jobConfigFieldProvider)
	}
}
