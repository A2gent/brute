package http

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func TestRenamedAgentResolvesFormerIDForLoopsAndSessions(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	root, global := t.TempDir(), t.TempDir()
	if err := store.SetSetting(agentDefinitionsFolderSettingKey, global); err != nil {
		t.Fatal(err)
	}
	projectID := "app"
	if err := store.SaveProject(&storage.Project{ID: projectID, Name: projectID, Folder: &root, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(global, "director", "agent.yaml"):         "agent: {id: director, name: Director}\nruntime: {type: host}\n",
		filepath.Join(root, "agents", "director", "agent.yaml"): "extends: director\nreplaces: [rebel-producer]\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	saveHostAgentDefinition(t, store, "rebel-producer")

	job := &storage.RecurringJob{ID: "job-alias", ProjectID: &projectID, UnifiedAgentID: "rebel-producer"}
	if cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch); cfgErr != nil {
		t.Fatalf("loop with a former agent ID rejected: %+v", cfgErr)
	}

	job.LaunchAgentID = "rebel-producer"
	if resp := server.jobToResponse(job); resp.UnifiedAgentID != "director" || resp.LaunchAgentID != "director" {
		t.Fatalf("response agent = %q / %q, want director", resp.UnifiedAgentID, resp.LaunchAgentID)
	}

	sess := &session.Session{ProjectID: &projectID, Metadata: map[string]interface{}{"unified_agent_id": "rebel-producer"}}
	def, err := server.unifiedAgentDefinitionForSession(sess)
	if err != nil || def.Agent.ID != "director" {
		t.Fatalf("definition = %+v, err = %v, want director", def, err)
	}

	job.UnifiedAgentID = "rebel-unknown"
	if cfgErr := server.validateJobLaunchConfig(context.Background(), job, jobModelCatalogFetch); cfgErr == nil || cfgErr.Field != jobConfigFieldAgent {
		t.Fatalf("config error = %+v, want field %q", cfgErr, jobConfigFieldAgent)
	}
}
