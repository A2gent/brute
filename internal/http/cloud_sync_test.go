package http

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/cloudsync"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/storage"
)

type fakeCloudItem struct {
	name, hash string
	content    []byte
}

func newFakeCloud(t *testing.T) (*httptest.Server, map[cloudRef]fakeCloudItem) {
	t.Helper()
	items := map[cloudRef]fakeCloudItem{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sq_agent" {
			http.Error(w, `{"error":"invalid api key"}`, http.StatusUnauthorized)
			return
		}
		query := r.URL.Query()
		ref := cloudRef{query.Get("kind"), query.Get("key")}
		switch {
		case r.URL.Path == cloudItemsPath:
			manifest := []cloudManifestItem{}
			for ref, item := range items {
				manifest = append(manifest, cloudManifestItem{cloudRef: ref, Name: item.name, Hash: item.hash, Size: int64(len(item.content)), UpdatedBy: "Laptop", UpdatedAt: time.Now()})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": manifest})
		case r.Method == http.MethodGet:
			_, _ = w.Write(items[ref].content)
		case r.Method == http.MethodPut:
			if items[ref].hash != query.Get("expected_hash") {
				w.WriteHeader(http.StatusConflict)
				return
			}
			content, _ := io.ReadAll(r.Body)
			items[ref] = fakeCloudItem{query.Get("name"), query.Get("hash"), content}
		case r.Method == http.MethodDelete:
			delete(items, ref)
		}
	}))
	t.Cleanup(server.Close)
	return server, items
}

func newCloudSyncMachine(t *testing.T, registryURL string) (*Server, string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	server := newProviderTestServer(t, cfg)
	soul := t.TempDir()
	project, err := server.store.GetProject(storage.SystemProjectSoulID)
	if err != nil {
		t.Fatal(err)
	}
	project.Folder = &soul
	if err := server.store.SaveProject(project); err != nil {
		t.Fatal(err)
	}
	saveRegistryIntegration(t, server, registryURL, true)
	return server, soul
}

func writeCloudSyncFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readCloudSyncFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func cloudSyncStates(t *testing.T, server *Server) map[cloudRef]string {
	t.Helper()
	rec := httptest.NewRecorder()
	server.handleCloudSyncStatus(rec, httptest.NewRequest(http.MethodGet, "/cloud-sync", nil))
	var status cloudSyncStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil || !status.Connected {
		t.Fatalf("status = %s, %v", rec.Body.String(), err)
	}
	states := map[cloudRef]string{}
	for _, item := range status.Items {
		states[item.cloudRef] = item.State
	}
	return states
}

func runCloudSync(t *testing.T, server *Server, action string, force bool, refs ...cloudRef) map[cloudRef]string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"items": refs, "force": force})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/cloud-sync/"+action, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	server.router.ServeHTTP(rec, req)
	var response struct {
		Results []cloudSyncResult `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", action, rec.Code, rec.Body.String())
	}
	failures := map[cloudRef]string{}
	for _, result := range response.Results {
		if !result.OK {
			failures[result.cloudRef] = result.Error
		}
	}
	return failures
}

const cloudSyncAgentYAML = `version: "1"
agent:
  id: dev
  name: Dev
runtime:
  type: host
instructions:
  system_file: system.md
local:
  host_port: 5999
`

func TestCloudSyncMovesPromptsAgentsAndSkillsBetweenMachines(t *testing.T) {
	cloud, items := newFakeCloud(t)
	first, firstSoul := newCloudSyncMachine(t, cloud.URL)
	second, secondSoul := newCloudSyncMachine(t, cloud.URL)

	prompt := cloudRef{cloudKindPrompt, gitCommitPromptTemplateSettingKey}
	agent := cloudRef{cloudKindAgent, "dev"}
	agentSkill := cloudRef{cloudKindSkill, "dev/review"}
	globalSkill := cloudRef{cloudKindSkill, "notes.md"}
	refs := []cloudRef{agentSkill, globalSkill, agent, prompt}

	if err := first.store.SaveSettings(map[string]string{gitCommitPromptTemplateSettingKey: "Commit it", agentNameSettingKey: "First"}); err != nil {
		t.Fatal(err)
	}
	if err := second.store.SaveSettings(map[string]string{agentNameSettingKey: "Second"}); err != nil {
		t.Fatal(err)
	}
	writeCloudSyncFile(t, filepath.Join(firstSoul, "agents/dev/agent.yaml"), cloudSyncAgentYAML)
	writeCloudSyncFile(t, filepath.Join(firstSoul, "agents/dev/system.md"), "Be brief")
	writeCloudSyncFile(t, filepath.Join(firstSoul, "agents/dev/.env"), "TOKEN=secret")
	writeCloudSyncFile(t, filepath.Join(firstSoul, "agents/dev/skills/review/SKILL.md"), "Review")
	writeCloudSyncFile(t, filepath.Join(firstSoul, "skills/notes.md"), "Notes")

	if failures := runCloudSync(t, first, "push", false, refs...); len(failures) != 0 {
		t.Fatalf("push failures = %v", failures)
	}
	uploaded, err := cloudsync.Unpack(items[agent].content)
	if err != nil || len(uploaded) != 2 || strings.Contains(string(uploaded[cloudAgentFile].Data), "5999") {
		t.Fatalf("uploaded agent = %v, %v", uploaded, err)
	}

	for _, ref := range refs {
		if got := cloudSyncStates(t, second)[ref]; got != cloudsync.StateCloudOnly {
			t.Fatalf("%v on second machine = %s", ref, got)
		}
	}
	if failures := runCloudSync(t, second, "pull", false, refs...); len(failures) != 0 {
		t.Fatalf("pull failures = %v", failures)
	}
	settings, _ := second.store.GetSettings()
	if settings[gitCommitPromptTemplateSettingKey] != "Commit it" || settings[agentNameSettingKey] != "Second" {
		t.Fatalf("settings = %v", settings)
	}
	if record, err := second.store.GetAgentDefinition("dev"); err != nil || record.Name != "Dev" {
		t.Fatalf("agent = %+v, %v", record, err)
	}
	if got := readCloudSyncFile(t, filepath.Join(secondSoul, "agents/dev/skills/review/SKILL.md")); got != "Review" {
		t.Fatalf("skill = %q", got)
	}
	for _, server := range []*Server{first, second} {
		states := cloudSyncStates(t, server)
		for _, ref := range refs {
			if states[ref] != cloudsync.StateSynced {
				t.Fatalf("%v = %s", ref, states[ref])
			}
		}
	}

	writeCloudSyncFile(t, filepath.Join(firstSoul, "agents/dev/system.md"), "Be kind")
	writeCloudSyncFile(t, filepath.Join(secondSoul, "agents/dev/system.md"), "Be strict")
	if failures := runCloudSync(t, first, "push", false, agent); len(failures) != 0 {
		t.Fatalf("second push = %v", failures)
	}
	if got := cloudSyncStates(t, second)[agent]; got != cloudsync.StateConflict {
		t.Fatalf("state = %s", got)
	}
	for _, action := range []string{"push", "pull"} {
		if failures := runCloudSync(t, second, action, false, agent); failures[agent] == "" {
			t.Fatalf("%s overwrote a conflict without force", action)
		}
	}
	if failures := runCloudSync(t, second, "pull", true, agent); len(failures) != 0 {
		t.Fatalf("forced pull = %v", failures)
	}
	if got := readCloudSyncFile(t, filepath.Join(secondSoul, "agents/dev/system.md")); got != "Be kind" {
		t.Fatalf("system.md = %q", got)
	}
	backups, _ := filepath.Glob(filepath.Join(second.config.DataPath, "backups/cloud-sync/*-agent-dev.tar.gz"))
	if len(backups) != 1 {
		t.Fatalf("backups = %v", backups)
	}
	saved, err := cloudsync.Unpack([]byte(readCloudSyncFile(t, backups[0])))
	if err != nil || string(saved["system.md"].Data) != "Be strict" {
		t.Fatalf("backup = %v, %v", saved, err)
	}

	if failures := runCloudSync(t, first, "delete", false, agent); len(failures) != 0 {
		t.Fatalf("delete = %v", failures)
	}
	if got := cloudSyncStates(t, first)[agent]; got != cloudsync.StateLocalOnly {
		t.Fatalf("after delete = %s", got)
	}
}

func TestCloudSyncRefusesForeignSettingsAndPaths(t *testing.T) {
	cloud, items := newFakeCloud(t)
	server, soul := newCloudSyncMachine(t, cloud.URL)
	files := cloudsync.Files{cloudPromptFile: {Data: []byte("x")}, "SKILL.md": {Data: []byte("x")}, cloudAgentFile: {Data: []byte(cloudSyncAgentYAML)}}
	packed, err := cloudsync.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	refs := []cloudRef{
		{cloudKindPrompt, a2aRegistryURLSettingKey},
		{cloudKindAgent, "../evil"},
		{cloudKindAgent, "other"},
		{cloudKindSkill, "../evil"},
		{cloudKindSkill, "missing-agent/skill"},
	}
	for _, ref := range refs {
		items[ref] = fakeCloudItem{ref.Key, files.Hash(), packed}
	}
	if failures := runCloudSync(t, server, "pull", true, refs...); len(failures) != len(refs) {
		t.Fatalf("failures = %v", failures)
	}
	bound := cloudsync.Files{cloudAgentFile: {Data: []byte(strings.Replace(cloudSyncAgentYAML, "instructions:\n  system_file: system.md\n", "workspace:\n  scope: configured_project\n", 1))}}
	if packed, err = cloudsync.Pack(bound); err != nil {
		t.Fatal(err)
	}
	dev := cloudRef{cloudKindAgent, "dev"}
	items[dev] = fakeCloudItem{"Dev", bound.Hash(), packed}
	if failures := runCloudSync(t, server, "pull", true, dev); failures[dev] == "" {
		t.Fatal("installed an agent that cannot be imported")
	}
	if entries, _ := os.ReadDir(filepath.Join(soul, "agents")); len(entries) != 0 {
		t.Fatalf("installed %v", entries)
	}
}

func TestCloudSyncStatusListsLocalItemsWhenDisconnected(t *testing.T) {
	server, soul := newCloudSyncMachine(t, "http://127.0.0.1:1")
	writeCloudSyncFile(t, filepath.Join(soul, "skills/notes.md"), "Notes")
	rec := httptest.NewRecorder()
	server.handleCloudSyncStatus(rec, httptest.NewRequest(http.MethodGet, "/cloud-sync", nil))
	var status cloudSyncStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Connected || status.Error == "" || len(status.Items) == 0 {
		t.Fatalf("status = %+v", status)
	}
}

func TestCloudPromptsAreStoredAsSettings(t *testing.T) {
	server, _ := newCloudSyncMachine(t, "http://127.0.0.1:1")
	want := map[string]string{}
	for _, prompt := range cloudPrompts {
		want[prompt.key] = prompt.name
	}
	if err := server.store.SaveSettings(want); err != nil {
		t.Fatal(err)
	}
	got, err := server.store.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s is not a managed setting", key)
		}
	}
}

func TestCloudSyncRejectsForeignWebsites(t *testing.T) {
	server, _ := newCloudSyncMachine(t, "http://127.0.0.1:1")
	tests := []struct {
		origin, contentType string
		blocked             bool
	}{
		{"https://evil.example", "application/json", true},
		{"null", "application/json", true},
		{"", "text/plain", true},
		{"http://127.0.0.1:1420", "application/json", false},
		{"https://my.a2gent.net", "application/json", false},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodPost, "/cloud-sync/delete", strings.NewReader(`{"items":[]}`))
		req.Header.Set("Content-Type", tt.contentType)
		req.Header.Set("Origin", tt.origin)
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, req)
		if (rec.Code == http.StatusForbidden) != tt.blocked {
			t.Errorf("origin %q with %s = %d", tt.origin, tt.contentType, rec.Code)
		}
	}
}
