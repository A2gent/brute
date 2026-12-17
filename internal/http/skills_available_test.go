package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/storage"
)

func TestHandleListAvailableSkills(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	root := t.TempDir()
	agentDir := filepath.Join(root, "agents", "director")
	writeHTTPTestFile(t, filepath.Join(root, "release", "SKILL.md"), "---\nname: Release Notes\ndescription: Write notes\n---\nBody")
	writeHTTPTestFile(t, filepath.Join(root, "off", "SKILL.md"), "---\nname: off\n---\nBody")
	writeHTTPTestFile(t, filepath.Join(agentDir, "skills", "pr", "SKILL.md"), "---\nname: pr\ndescription: PR body\nmetadata:\n  credits:\n    author: Dex\n---\n# Other heading")
	if err := store.SaveSettings(map[string]string{
		skillsFolderSettingKey:                   root,
		externalMarkdownDisabledSkillsSettingKey: `["off/SKILL.md"]`,
	}); err != nil {
		t.Fatal(err)
	}
	for id, dir := range map[string]string{"director": agentDir, "plain": filepath.Join(root, "agents", "plain")} {
		yaml := "version: \"1\"\nagent:\n  id: " + id + "\n  name: " + id + "\nruntime:\n  type: host\nlocal:\n  definition_dir: " + dir + "\n"
		if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{ID: id, Name: id, Runtime: agentdef.RuntimeHost, DefinitionYAML: yaml}); err != nil {
			t.Fatal(err)
		}
	}

	list := func(query string, code int) []availableSkill {
		t.Helper()
		rec := httptest.NewRecorder()
		server.handleListAvailableSkills(rec, httptest.NewRequest(http.MethodGet, "/skills/available"+query, nil))
		var response struct {
			Skills []availableSkill `json:"skills"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != code {
			t.Fatalf("status = %d, want %d: %s", rec.Code, code, rec.Body.String())
		}
		return response.Skills
	}

	want := []availableSkill{{Command: "release-notes", Name: "Release Notes", Description: "Write notes", Path: filepath.Join(root, "release", "SKILL.md")}}
	if got := list("", http.StatusOK); !reflect.DeepEqual(got, want) {
		t.Fatalf("main agent skills = %+v, want %+v", got, want)
	}
	want = []availableSkill{{Command: "pr", Name: "pr", Description: "PR body", Path: filepath.Join(agentDir, "skills", "pr", "SKILL.md")}}
	if got := list("?agent_id=director", http.StatusOK); !reflect.DeepEqual(got, want) {
		t.Fatalf("director skills = %+v, want %+v", got, want)
	}
	if got := list("?agent_id=plain", http.StatusOK); got == nil || len(got) != 0 {
		t.Fatalf("agent without skills must get an empty list, got %+v", got)
	}
	list("?agent_id=missing", http.StatusNotFound)

	def, _, err := server.definitionForUnifiedAgent("director", "")
	if err != nil {
		t.Fatal(err)
	}
	if prompt := server.appendAgentDefinitionSkillsSection("", def); !strings.Contains(prompt, "starts with /<skill-name>") {
		t.Fatalf("prompt does not explain slash invocation: %s", prompt)
	}
}
