package http

import (
	"context"
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func routedChildMetadata(parentID string) map[string]interface{} {
	return map[string]interface{}{
		"source": "direct_agent_session", "parent_session_id": parentID,
		"provider": "automatic_router", "routed_provider": "fallback_chain:mid-tier",
		"last_llm_provider": "anthropic", "last_llm_model": "opus",
	}
}

func TestRecordDirectAgentModelSurvivesCanceledRun(t *testing.T) {
	child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		_ = json.NewEncoder(w).Encode(SessionResponse{ID: "child", Metadata: routedChildMetadata("parent")})
	}))
	defer child.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sess := &session.Session{ID: "parent"}

	recordDirectAgentModel(ctx, sess, child.Client(), child.URL, "child")

	if sess.Metadata["last_llm_provider"] != "anthropic" || sess.Metadata["last_llm_model"] != "opus" {
		t.Fatalf("metadata = %v", sess.Metadata)
	}
}

func TestSetDirectAgentModelIgnoresRouterOnlyChild(t *testing.T) {
	sess := &session.Session{ID: "parent"}
	if setDirectAgentModel(sess, map[string]interface{}{"provider": "automatic_router", "routed_provider": "fallback_chain:light"}) || len(sess.Metadata) != 0 {
		t.Fatalf("router recorded as a model: %v", sess.Metadata)
	}
}

func TestGetSessionReadsModelOfStoppedAgent(t *testing.T) {
	for _, agentRunning := range []bool{false, true} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		server, _ := newUnifiedAgentsTestServer(t)
		parent, err := server.sessionManager.Create("build")
		if err != nil {
			t.Fatal(err)
		}

		agentStore, err := storage.NewSQLiteStore(filepath.Join(home, ".a2gent-data", "local-agents", "agent-tester"))
		if err != nil {
			t.Fatal(err)
		}
		agentSessions := session.NewManager(agentStore)
		child, err := agentSessions.Create("build")
		if err != nil {
			t.Fatal(err)
		}
		child.Metadata = routedChildMetadata(parent.ID)
		if err := agentSessions.Save(child); err != nil {
			t.Fatal(err)
		}
		if agentRunning {
			defer agentStore.Close()
		} else if err := agentStore.Close(); err != nil {
			t.Fatal(err)
		}

		parent.Metadata = map[string]interface{}{"unified_agent_id": "tester"}
		addDockerChildSessionEntry(parent, &LocalDockerAgent{Name: "agent-tester", APIURL: "http://127.0.0.1:1"}, child.ID, nil)
		parent.SetStatus(session.StatusCompleted)
		if err := server.sessionManager.Save(parent); err != nil {
			t.Fatal(err)
		}

		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodGet, "/sessions/"+parent.ID, nil))
		var resp SessionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Metadata["last_llm_provider"] != "anthropic" || resp.Metadata["last_llm_model"] != "opus" {
			t.Fatalf("running=%v metadata = %v", agentRunning, resp.Metadata)
		}
	}
}
