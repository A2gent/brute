package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/storage"
)

type fakeDirectorAgent struct {
	server         *Server
	skillsFolder   string
	agentDir       string
	containerState string
	removed        int
}

func newFakeDirectorAgent(t *testing.T) *fakeDirectorAgent {
	t.Helper()
	server, store := newUnifiedAgentsTestServer(t)
	root := t.TempDir()
	fake := &fakeDirectorAgent{server: server, skillsFolder: root, agentDir: filepath.Join(root, "agents", "director"), containerState: "exited"}
	oldRunCommand := runCommand
	t.Cleanup(func() { runCommand = oldRunCommand })
	runCommand = func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "ps":
			raw, err := json.Marshal(dockerPSRow{
				ID: "director-id", Image: "a2gent-brute:latest", State: fake.containerState, Names: "agent-director",
				Labels: localAgentManagerLabelKey + "=" + localAgentManagerLabelValue + "," + dockerRuntimeAgentDefLabelKey + "=director",
			})
			return string(raw), err
		case "rm":
			fake.removed++
		}
		return "", nil
	}
	if err := store.SaveSettings(map[string]string{skillsFolderSettingKey: root}); err != nil {
		t.Fatal(err)
	}
	yaml := "version: \"1\"\nagent:\n  id: director\n  name: Director\nruntime:\n  type: host\nlocal:\n  definition_dir: " + fake.agentDir + "\n"
	writeHTTPTestFile(t, filepath.Join(fake.agentDir, "agent.yaml"), yaml)
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{ID: "director", Name: "Director", Runtime: agentdef.RuntimeHost, DefinitionYAML: yaml}); err != nil {
		t.Fatal(err)
	}
	return fake
}

func TestHandleMoveSkill(t *testing.T) {
	director := newFakeDirectorAgent(t)
	server, root, agentDir := director.server, director.skillsFolder, director.agentDir
	packaged := filepath.Join(root, "wayfinder", "SKILL.md")
	flat := filepath.Join(root, "notes.md")
	nested := filepath.Join(root, "vendor", "docs", "README.md")
	writeHTTPTestFile(t, packaged, "# Wayfinder\n")
	writeHTTPTestFile(t, filepath.Join(root, "wayfinder", "agents", "openai.yaml"), "x: 1\n")
	writeHTTPTestFile(t, flat, "# Notes\n")
	writeHTTPTestFile(t, nested, "# Docs\n")

	move := func(path, agentID string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"skill_path": path, "agent_id": agentID})
		rec := httptest.NewRecorder()
		server.handleMoveSkill(rec, httptest.NewRequest(http.MethodPost, "/skills/move", bytes.NewReader(body)))
		return rec
	}
	expect := func(rec *httptest.ResponseRecorder, code int) {
		t.Helper()
		if rec.Code != code {
			t.Fatalf("status = %d, want %d: %s", rec.Code, code, rec.Body.String())
		}
	}

	expect(move(packaged, "missing"), http.StatusNotFound)
	expect(move(nested, "director"), http.StatusBadRequest)
	expect(move(packaged, "director"), http.StatusOK)
	if director.removed != 1 {
		t.Fatalf("stopped container with the old prompt was removed %d times, want 1", director.removed)
	}
	director.containerState = "running"
	rec := move(flat, "director")
	expect(rec, http.StatusOK)
	if director.removed != 1 || !strings.Contains(rec.Body.String(), `"agent_busy":true`) {
		t.Fatalf("busy agent must keep running: removed = %d, body = %s", director.removed, rec.Body.String())
	}

	for _, path := range []string{"wayfinder/SKILL.md", "wayfinder/agents/openai.yaml", "notes.md"} {
		if _, err := os.Stat(filepath.Join(agentDir, "skills", path)); err != nil {
			t.Fatalf("skill file was not moved: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Dir(packaged)); !os.IsNotExist(err) {
		t.Fatalf("general skill folder still exists: %v", err)
	}
	def, _, err := server.definitionForUnifiedAgent("director", "")
	if err != nil {
		t.Fatal(err)
	}
	if prompt := server.appendAgentDefinitionSkillsSection("", def); !strings.Contains(prompt, "wayfinder/SKILL.md") {
		t.Fatalf("agent prompt does not list the moved skill: %s", prompt)
	}

	writeHTTPTestFile(t, packaged, "# Newer\n")
	expect(move(packaged, "director"), http.StatusConflict)
	if _, err := os.Stat(packaged); err != nil {
		t.Fatalf("conflicting skill must stay in place: %v", err)
	}
}
