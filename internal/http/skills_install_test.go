package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/storage"
)

func serveGitHubRepository(t *testing.T, repository string, files map[string]string) {
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, "gitconfig")
	writeHTTPTestFile(t, config, "[url \"file://"+root+"/\"]\n\tinsteadOf = https://github.com/\n[user]\n\tname = Test\n\temail = test@example.com\n")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")

	repoDir := filepath.Join(root, repository)
	for path, content := range files {
		writeHTTPTestFile(t, filepath.Join(repoDir, path), content)
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."}, {"commit", "--quiet", "-m", "skills"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = scrubInheritedGitEnv(os.Environ())
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
}

func installSkillRequest(server *Server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	server.handleInstallSkill(rec, httptest.NewRequest(http.MethodPost, "/skills/registry/install", strings.NewReader(body)))
	return rec
}

func TestHandleInstallSkillToAgentWithDependencies(t *testing.T) {
	director := newFakeDirectorAgent(t)
	serveGitHubRepository(t, "acme/tools", map[string]string{
		"skills/talk/grill-me/SKILL.md": "---\nname: grill-me\n---\nCall the Skill tool with \"grilling\".",
		"skills/talk/grilling/SKILL.md": "---\nname: grilling\n---\nAsk.",
		"skills/csv/SKILL.md":           "---\nname: csv\n---\nParse.",
	})
	skillsDir := filepath.Join(director.agentDir, "skills")
	install := func(skillID, agentID string, wantStatus int) string {
		t.Helper()
		rec := installSkillRequest(director.server, `{"provider":"skills.sh","skill_id":"`+skillID+`","agent_id":"`+agentID+`"}`)
		if rec.Code != wantStatus {
			t.Fatalf("install %s: status = %d, want %d: %s", skillID, rec.Code, wantStatus, rec.Body.String())
		}
		return rec.Body.String()
	}
	expect := func(body string, want map[string]any) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		want["success"], want["message"] = true, got["message"]
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("response = %s\nwant %s", gotJSON, wantJSON)
		}
	}
	skill := func(name string) map[string]string {
		return map[string]string{"name": name, "path": filepath.Join(skillsDir, name)}
	}

	install("acme/tools/grill-me", "missing", http.StatusNotFound)
	expect(install("acme/tools/grill-me", "director", http.StatusOK), map[string]any{
		"name": "acme/tools/grill-me", "path": filepath.Join(skillsDir, "grill-me"), "agent_busy": false,
		"installed": []any{skill("grill-me"), skill("grilling")}, "skipped": []string{},
	})
	if director.removed != 1 {
		t.Fatalf("idle container was removed %d times, want 1", director.removed)
	}
	if body := install("acme/tools/grill-me", "director", http.StatusConflict); !strings.Contains(body, "already installed") {
		t.Fatalf("unexpected conflict message: %s", body)
	}

	director.containerState = "running"
	expect(install("acme/tools", "director", http.StatusOK), map[string]any{
		"name": "acme/tools", "path": skillsDir, "agent_busy": true,
		"installed": []any{skill("csv")}, "skipped": []string{"grill-me", "grilling"},
	})
	if director.removed != 1 {
		t.Fatal("busy agent must keep running")
	}
	if entries, err := os.ReadDir(director.skillsFolder); err != nil || len(entries) != 1 {
		t.Fatalf("global skills folder must stay unchanged: %v, %v", entries, err)
	}

	def, _, err := director.server.definitionForUnifiedAgent("director", "")
	if err != nil {
		t.Fatal(err)
	}
	prompt := director.server.appendAgentDefinitionSkillsSection("", def)
	want := "Available skills (use Read tool to load):\nWhen a skill says to call the Skill tool with a name, Read the file listed here for that name instead.\n\n- csv [csv/SKILL.md]"
	if !strings.Contains(prompt, want) {
		t.Fatalf("prompt does not explain how to load a skill: %s", prompt)
	}
}

func TestHandleInstallSkillFromClawhubToAgent(t *testing.T) {
	director := newFakeDirectorAgent(t)
	clawhub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(skillArchive(t))
	}))
	t.Cleanup(clawhub.Close)
	director.server.clawhubURL = clawhub.URL
	const body = `{"provider":"clawhub","skill_id":"vetter","owner_handle":"acme","agent_id":"director"}`

	rec := installSkillRequest(director.server, body)
	var response SkillInstallResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	path := filepath.Join(director.agentDir, "skills", "vetter")
	if response.Path != path || len(response.Installed) != 1 || response.Installed[0].Path != path || response.Skipped == nil {
		t.Fatalf("unexpected response: %s", rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(path, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if rec := installSkillRequest(director.server, body); rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleInstallSkillRejectsAgentWithoutFolder(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{
		ID: "floating", Name: "Floating", Runtime: "host",
		DefinitionYAML: "version: \"1\"\nagent:\n  id: floating\n  name: Floating\nruntime:\n  type: host\n",
	}); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"clawhub", "skills.sh"} {
		rec := installSkillRequest(server, `{"provider":"`+provider+`","skill_id":"acme/tools/pdf","agent_id":"floating"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no local folder") {
			t.Fatalf("%s: status = %d: %s", provider, rec.Code, rec.Body.String())
		}
	}
}
