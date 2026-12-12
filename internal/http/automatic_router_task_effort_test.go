package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
)

func effortChainServer() *Server {
	cfg := config.DefaultConfig()
	cfg.Providers[string(config.ProviderOpenAICodex)] = config.Provider{
		Name:    string(config.ProviderOpenAICodex),
		APIKey:  "test-key",
		BaseURL: "http://127.0.0.1:1",
		Model:   "gpt-5.6-codex",
	}
	node := func(model string) config.FallbackChainNode {
		return config.FallbackChainNode{Provider: string(config.ProviderOpenAICodex), Model: model}
	}
	cfg.FallbackAggregates = []config.FallbackAggregate{{
		ID:           "work",
		Name:         "work",
		Chain:        []config.FallbackChainNode{node("default-a"), node("default-b")},
		EffortChains: map[string][]config.FallbackChainNode{"high": {node("high-a"), node("high-b")}},
	}}
	return &Server{config: cfg}
}

func TestFallbackNodesForSessionPicksTaskEffortChain(t *testing.T) {
	server := effortChainServer()
	ref := config.ProviderType(config.FallbackAggregateRefFromID("work"))

	cases := map[string]string{"": "default-a", "low": "default-a", "high": "high-a"}
	for effort, wantModel := range cases {
		sess := session.New("build")
		if effort != "" {
			sess.Metadata[sessionTaskEffortMetadataKey] = effort
		}
		chain, err := server.fallbackNodesForSession(ref, sess)
		if err != nil {
			t.Fatalf("effort %q: %v", effort, err)
		}
		if chain[0].Model != wantModel {
			t.Fatalf("effort %q starts on %q, want %q", effort, chain[0].Model, wantModel)
		}
	}
}

func TestNormalizeAndValidateFallbackEffortChains(t *testing.T) {
	server := effortChainServer()
	nodes := server.config.FallbackAggregates[0].Chain

	chains, err := server.normalizeAndValidateFallbackEffortChains(map[string][]config.FallbackChainNode{" High ": nodes, "low": nil})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if len(chains) != 1 || len(chains["high"]) != 2 {
		t.Fatalf("unexpected chains: %+v", chains)
	}
	if chains, err := server.normalizeAndValidateFallbackEffortChains(map[string][]config.FallbackChainNode{"low": nil}); err != nil || chains != nil {
		t.Fatalf("empty variants = %+v, %v; want nil", chains, err)
	}
	if _, err := server.normalizeAndValidateFallbackEffortChains(map[string][]config.FallbackChainNode{"any": nodes}); err == nil || !strings.Contains(err.Error(), "effort") {
		t.Fatalf("error = %v, want invalid effort", err)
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
