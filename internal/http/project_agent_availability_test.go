package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/storage"
)

func TestProjectDisabledAgentsAreHiddenFromTheModel(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	now := time.Now()
	projectID, otherID := "project-a", "project-b"
	for id, settings := range map[string]map[string]string{
		projectID: {projectDisabledAgentsKey: `["painter"]`},
		otherID:   {projectDisabledAgentsKey: `not json`},
	} {
		if err := store.SaveProject(&storage.Project{ID: id, Name: id, Settings: settings, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	saveAgent := func(id string, scope *string) {
		yaml := "version: \"1\"\nagent:\n  id: " + id + "\n  name: " + id + "\nruntime:\n  type: host\n"
		record := &storage.AgentDefinitionRecord{ID: id, Name: id, Runtime: "host", ProjectID: scope, DefinitionYAML: yaml, CreatedAt: now, UpdatedAt: now}
		if err := store.SaveAgentDefinition(record); err != nil {
			t.Fatal(err)
		}
	}
	saveAgent("painter", nil)
	saveAgent("reviewer", nil)
	saveAgent("local-dev", &projectID)

	for id, painterVisible := range map[string]bool{projectID: false, otherID: true, "": true} {
		sess, err := server.sessionManager.Create("build")
		if err != nil {
			t.Fatal(err)
		}
		if id != "" {
			sess.ProjectID = &id
		}
		if err := server.sessionManager.Save(sess); err != nil {
			t.Fatal(err)
		}
		section, _ := server.resolveSubAgentsSection(sess)
		result, err := (&listAgentsTool{server: server}).Execute(context.WithValue(t.Context(), "session_id", sess.ID), json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		for name, output := range map[string]string{"prompt": section, "list_agents": result.Output} {
			if got := strings.Contains(output, "painter"); got != painterVisible {
				t.Errorf("project %q %s: painter visible = %v, want %v", id, name, got, painterVisible)
			}
			if !strings.Contains(output, "reviewer") {
				t.Errorf("project %q %s: enabled agent is missing", id, name)
			}
		}
		if server.resolveAgentMention(sess, "@painter draw") == nil {
			t.Errorf("project %q: explicit mention must reach a disabled agent", id)
		}
	}

	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/"+projectID+"/agents/availability", nil))
	var got []projectAgentAvailability
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("availability: %d %s", rec.Code, rec.Body.String())
	}
	state := map[string][2]bool{}
	for _, agent := range got {
		state[agent.ID] = [2]bool{agent.Enabled, agent.ProjectOnly}
	}
	want := map[string][2]bool{"painter": {false, false}, "reviewer": {true, false}, "local-dev": {true, true}}
	for id, expected := range want {
		if actual, ok := state[id]; !ok || actual != expected {
			t.Errorf("%s = %v (present %v), want [enabled project_only] %v", id, actual, ok, expected)
		}
	}
}
