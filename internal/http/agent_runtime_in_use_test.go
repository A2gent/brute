package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/storage"
)

func TestHostRuntimeKeepsWorkingAgents(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(hostAgentHelperEnv, "1")
	server, store := newUnifiedAgentsTestServer(t)
	for _, id := range []string{"proj-a", "proj-b"} {
		root := t.TempDir()
		if err := store.SaveProject(&storage.Project{ID: id, Name: id, Folder: &root, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	def := &agentdef.Definition{
		Agent:     agentdef.AgentMeta{ID: "shared-coder", Name: "Coder"},
		Runtime:   agentdef.Runtime{Type: agentdef.RuntimeHost},
		Workspace: agentdef.Workspace{Scope: agentdef.WorkspaceScopeCurrentProject},
	}
	t.Cleanup(server.hostRuntime.stopAll)
	ensure := func(projectID string) *LocalDockerAgent {
		t.Helper()
		agent, err := server.dockerRuntime.ensureAgentContainer(t.Context(), def, projectID)
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	setStatus := func(agent *LocalDockerAgent, status string) {
		t.Helper()
		resp, err := nethttp.Get(agent.APIURL + "/set-status/" + status)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	expireGrace := func(agent *LocalDockerAgent) {
		server.dockerRuntime.mu.Lock()
		defer server.dockerRuntime.mu.Unlock()
		server.dockerRuntime.lastUsed[agent.Name] = time.Now().Add(-2 * agentStartGrace)
	}
	listed := func() int { return len(server.hostRuntime.list()) }

	a := ensure("proj-a")
	b := ensure("proj-b")
	if a.APIURL == b.APIURL || listed() != 2 {
		t.Fatal("an agent just handed out to another project must survive")
	}

	setStatus(a, "running")
	expireGrace(a)
	ensure("proj-b")
	if listed() != 2 {
		t.Fatal("an agent working in another project was stopped")
	}

	if err := store.SaveSettings(map[string]string{globalSystemPromptSettingKey: "New prompt."}); err != nil {
		t.Fatal(err)
	}
	if again := ensure("proj-a"); again.Status != a.Status {
		t.Fatalf("changed settings restarted a working agent: %s -> %s", a.Status, again.Status)
	}
	setStatus(a, "completed")
	if again := ensure("proj-a"); again.Status == a.Status {
		t.Fatal("an idle agent must restart to pick up changed settings")
	}

	expireGrace(a)
	ensure("proj-b")
	if listed() != 1 {
		t.Fatal("an idle instance of another project must be stopped")
	}
}

func TestBrokenAgentStreamExplainsFailure(t *testing.T) {
	child := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		_, _ = io.WriteString(w, `{"type":"status","status":"running"}`+"\n")
		w.(nethttp.Flusher).Flush()
		panic(nethttp.ErrAbortHandler)
	}))
	defer child.Close()
	_, err := postLocalDockerAgentChatStream(t.Context(), child.Client(), child.URL+"/sessions/x/chat/stream", ChatRequest{Message: "hi"}, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "agent process stopped before finishing") || strings.Contains(err.Error(), child.URL) {
		t.Fatalf("unclear stream failure: %v", err)
	}
}

func TestDockerRuntimeRemovesOnlyIdleSiblings(t *testing.T) {
	status := "running"
	child := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]string{{"status": status}})
	}))
	defer child.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(child.URL, "http://"), ":")
	server, _ := newUnifiedAgentsTestServer(t)
	oldRunCommand := runCommand
	t.Cleanup(func() { runCommand = oldRunCommand })
	var removed []string
	runCommand = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "rm" {
			removed = append(removed, args[len(args)-1])
		}
		if args[0] != "ps" {
			return "", nil
		}
		var rows []string
		for _, name := range []string{"agent-planner__project-a", "agent-planner__project-b"} {
			row, _ := json.Marshal(dockerPSRow{
				ID: name, Image: "a2gent-brute:latest", State: "running", Names: name, Ports: "0.0.0.0:" + port + "->8080/tcp",
				Labels: localAgentManagerLabelKey + "=" + localAgentManagerLabelValue + "," + dockerRuntimeAgentDefLabelKey + "=planner",
			})
			rows = append(rows, string(row))
		}
		return strings.Join(rows, "\n"), nil
	}

	server.dockerRuntime.removeIdleSiblings(t.Context(), "planner", "agent-planner__project-b")
	if len(removed) != 0 {
		t.Fatalf("removed a working container: %v", removed)
	}
	status = "completed"
	server.dockerRuntime.removeIdleSiblings(t.Context(), "planner", "agent-planner__project-b")
	if !slices.Equal(removed, []string{"agent-planner__project-a"}) {
		t.Fatalf("idle sibling must be removed, got %v", removed)
	}
}
