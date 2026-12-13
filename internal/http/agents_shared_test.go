package http

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

func TestSharedAgentLifecycle(t *testing.T) {
	s, store := newUnifiedAgentsTestServer(t)
	root, global := t.TempDir(), t.TempDir()
	if err := store.SetSetting(agentDefinitionsFolderSettingKey, global); err != nil {
		t.Fatal(err)
	}
	for id, folder := range map[string]string{"app": root, "other": t.TempDir()} {
		if err := store.SaveProject(&storage.Project{ID: id, Name: id, Folder: &folder, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	base, overlay := filepath.Join(global, "coder"), filepath.Join(root, "agents", "coder")
	write := func(dir, file, text string) {
		t.Helper()
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(base, "agent.yaml", "agent: {id: coder, name: Disk}\n")
	if def, err := s.sharedAgentBase("coder"); err != nil || def.Agent.Name != "Disk" {
		t.Fatalf("disk base: %v %v", def, err)
	}
	write(base, "system.md", "Global instructions")
	saveStoredForTest(t, store, "coder", fmt.Sprintf("agent: {id: coder, name: Stored}\nruntime: {type: host}\nlocal: {definition_dir: %q}\ninstructions: {system_file: system.md}\n", base), nil)
	owner := "other"
	saveStoredForTest(t, store, "private", "agent: {id: private}", &owner)
	r := chi.NewRouter()
	r.Post("/projects/{projectID}/agents/shared", s.handleAttachSharedAgent)
	r.Delete("/unified-agents/{agentDefID}", s.handleDeleteAgentDefinition)
	request := func(method, path, id string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(fmt.Sprintf(`{"agent_id":%q}`, id))))
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	const attach = "/projects/app/agents/shared"
	request("POST", attach, "../outside", 400)
	request("POST", attach, "private", 404)
	request("POST", attach, "missing", 404)
	request("POST", attach, "coder", 201)
	request("POST", attach, "coder", 409)
	write(overlay, "agent.yaml", "extends: coder\ninstructions: {system_file: system.md}\n")
	write(overlay, "system.md", "Project instructions")
	for dir, name := range map[string]string{base: "Global", overlay: "Project"} {
		write(dir, "skills/test.md", "---\nname: "+name+" Skill\nstrategy: always\n---\nCheck code.")
	}
	merged, scope, err := s.definitionForUnifiedAgent("coder", "app")
	if err != nil || scope != "" || merged.Agent.Name != "Stored" || merged.Local.OverlayDir != overlay || merged.Local.DefinitionDir != base || merged.Instructions.System != "Global instructions\n\nProject instructions" {
		t.Fatalf("merge: %+v %q %v", merged, scope, err)
	}
	for _, id := range []string{"", "other"} {
		def, _, err := s.definitionForUnifiedAgent("coder", id)
		if err != nil || def.Local.OverlayDir != "" || def.Agent.Name != "Stored" {
			t.Fatalf("leaked merge: %s %+v %v", id, def, err)
		}
	}
	prompt, err := s.composeAgentSystemPrompt(merged, "app", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Global instructions", "Project instructions", "Global Skill", "Project Skill"} {
		if !strings.Contains(prompt, text) {
			t.Fatalf("missing %q: %s", text, prompt)
		}
	}
	req := createLocalDockerAgentRequest{Name: "coder", SystemPrompt: prompt}
	applyDockerOverlay(&req, merged, dockerWorkspaceBinding{})
	if len(req.Directories.Volumes) != 1 || req.Directories.Volumes[0].Mode != "ro" || !strings.Contains(req.SystemPrompt, "/soul/agents/coder-overlay/skills") || !strings.Contains(req.SystemPrompt, "/soul/agents/coder/skills") {
		t.Fatal("wrong overlay mount or paths")
	}
	req = createLocalDockerAgentRequest{Name: "coder", SystemPrompt: s.rewriteDockerWorkspacePrompt(prompt, "app")}
	applyDockerOverlay(&req, merged, dockerWorkspaceBinding{ProjectID: "app"})
	if len(req.Directories.Volumes) != 0 || !strings.Contains(req.SystemPrompt, "/workspace/agents/coder/skills") {
		t.Fatal("missing workspace skills")
	}
	project := listUnifiedForTest(t, s, "?project_id=app")
	if len(project) != 1 || !project[0].Shared || project[0].Definition.Local.OverlayDir != overlay || project[0].ProjectID != "app" {
		t.Fatalf("project: %+v", project)
	}
	var agents []UnifiedAgentResponse
	for _, entry := range listUnifiedForTest(t, s, "") {
		if entry.ID == "coder" {
			agents = append(agents, entry)
		}
	}
	if len(agents) != 1 || agents[0].Shared || agents[0].Definition.Local.OverlayDir != "" {
		t.Fatalf("global: %+v", agents)
	}
	fingerprint := s.overlayFingerprint(merged)
	write(overlay, "system.md", "Changed project instructions")
	updated, _, err := s.definitionForUnifiedAgent("coder", "app")
	if err != nil || fingerprint == "" || fingerprint == s.overlayFingerprint(updated) {
		t.Fatalf("overlay change not detected: %v", err)
	}
	const detach = "/unified-agents/coder?project_id=app"
	request("DELETE", detach, "", 200)
	request("DELETE", detach, "", 404)
	if _, err := os.Stat(overlay); !os.IsNotExist(err) {
		t.Fatal("overlay remains")
	}
	if _, err := os.Stat(filepath.Join(base, "agent.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetAgentDefinition("coder"); err != nil {
		t.Fatal(err)
	}
}
