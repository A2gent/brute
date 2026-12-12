package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
)

func taskEffortRouterServer() *Server {
	cfg := config.DefaultConfig()
	cfg.Providers[string(config.ProviderOpenAICodex)] = config.Provider{
		Name:    string(config.ProviderOpenAICodex),
		APIKey:  "test-key",
		BaseURL: "http://127.0.0.1:1",
		Model:   "gpt-5.6-codex",
	}
	// The router endpoint is unreachable, so a multi-rule decision falls back to the first candidate.
	cfg.Providers[string(config.ProviderAutoRouter)] = config.Provider{
		RouterProvider: string(config.ProviderOpenAICodex),
		RouterModel:    "gpt-5.6-codex",
		RouterRules: []config.RouterRule{
			{Match: "quick", Provider: string(config.ProviderOpenAICodex), TaskEffort: "low"},
			{Match: "hard", Provider: string(config.ProviderOpenAICodex), TaskEffort: "high"},
			{Match: "general", Provider: string(config.ProviderOpenAICodex)},
		},
	}
	return &Server{config: cfg}
}

func TestResolveExecutionTargetPrefiltersRulesBySessionTaskEffort(t *testing.T) {
	server := taskEffortRouterServer()

	cases := map[string]string{"": "general", "high": "hard"}
	for effort, wantRule := range cases {
		sess := session.New("build")
		if effort != "" {
			sess.Metadata[sessionTaskEffortMetadataKey] = effort
		}
		target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "fix tests", sess)
		if err != nil {
			t.Fatalf("effort %q: resolveExecutionTarget: %v", effort, err)
		}
		if target.RoutingRule != wantRule {
			t.Fatalf("effort %q routed to %q, want %q", effort, target.RoutingRule, wantRule)
		}
	}
}

func TestStickyRouteIsDroppedWhenRuleNoLongerFitsTaskEffort(t *testing.T) {
	server := taskEffortRouterServer()
	sess := session.New("build")
	sess.Metadata[sessionTaskEffortMetadataKey] = "high"
	sess.Metadata["routed_provider"] = string(config.ProviderOpenAICodex)
	sess.Metadata["routed_model"] = "gpt-5.6-codex"
	sess.Metadata["routed_rule"] = "quick"

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "next", sess)
	if err != nil {
		t.Fatalf("resolveExecutionTarget: %v", err)
	}
	if target.RoutingRule != "hard" {
		t.Fatalf("routed to %q, want hard", target.RoutingRule)
	}
}

func TestRouterRulesForSessionTaskEffortFallsBackWhenNoRuleFits(t *testing.T) {
	rules := []config.RouterRule{{Match: "hard", TaskEffort: "high"}}
	if got := routerRulesForSessionTaskEffort(rules, "low"); len(got) != 1 || got[0].Match != "hard" {
		t.Fatalf("expected unfiltered fallback, got %+v", got)
	}
}

func TestNormalizeAndValidateRouterRulesTaskEffort(t *testing.T) {
	server := taskEffortRouterServer()

	rules, err := server.normalizeAndValidateRouterRules([]config.RouterRule{
		{Match: "a", Provider: string(config.ProviderOpenAICodex), TaskEffort: " ANY "},
		{Match: "b", Provider: string(config.ProviderOpenAICodex), TaskEffort: "High"},
	})
	if err != nil {
		t.Fatalf("normalizeAndValidateRouterRules: %v", err)
	}
	if rules[0].TaskEffort != "" || rules[1].TaskEffort != "high" {
		t.Fatalf("unexpected normalized task effort: %+v", rules)
	}

	_, err = server.normalizeAndValidateRouterRules([]config.RouterRule{
		{Match: "c", Provider: string(config.ProviderOpenAICodex), TaskEffort: "extreme"},
	})
	if err == nil || !strings.Contains(err.Error(), "task_effort") {
		t.Fatalf("error = %v, want task_effort validation error", err)
	}
}

func TestCreateSessionStoresTaskEffort(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	create := func(effort string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(CreateSessionRequest{AgentID: "build", Queued: true, QueuePaused: true, TaskEffort: effort})
		rec := httptest.NewRecorder()
		server.handleCreateSession(rec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
		return rec
	}

	rec := create(" High ")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created CreateSessionResponse
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.TaskEffort != "high" {
		t.Fatalf("created task effort = %q, want high", created.TaskEffort)
	}
	stored, err := server.sessionManager.Get(created.ID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if sessionTaskEffort(stored) != "high" {
		t.Fatalf("stored task effort = %q, want high", sessionTaskEffort(stored))
	}

	if rec := create("any"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid effort status = %d, want 400", rec.Code)
	}
}
