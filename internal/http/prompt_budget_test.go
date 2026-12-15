package http

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func promptBudgetTestServer(t *testing.T) (*Server, *storage.SQLiteStore) {
	t.Helper()
	t.Setenv("TYPESAFE_API_KEY", "budget-test-key")
	server, store := newUnifiedAgentsTestServer(t)
	server.config.Tools.BrowserActEnabled = true
	server.config.Tools.WebRelevance.Enabled = true
	now := time.Now()
	yaml := "version: \"1\"\nagent:\n  id: reviewer\n  name: Reviewer\nruntime:\n  type: host\n"
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{ID: "reviewer", Name: "Reviewer", Runtime: "host", DefinitionYAML: yaml, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, integration := range []*storage.Integration{
		{ID: "jira-1", Provider: "jira", Name: "Work Jira", Mode: "duplex", Enabled: true, Config: map[string]string{}, CreatedAt: now, UpdatedAt: now},
		{ID: "exa-1", Provider: "exa", Name: "Exa Search", Mode: "duplex", Enabled: true, Config: map[string]string{}, CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.SaveIntegration(integration); err != nil {
			t.Fatal(err)
		}
	}
	folder := t.TempDir()
	if err := store.SaveProject(&storage.Project{ID: "proj-budget", Name: "Budget", Folder: &folder, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSubAgent(&storage.SubAgent{ID: "coder", Name: "Coder", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return server, store
}

func TestServerToolDefinitionsStayWithinBudget(t *testing.T) {
	server, _ := promptBudgetTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	defs := server.toolManagerForSession(sess).GetDefinitions()
	names := make(map[string]bool, len(defs))
	for _, def := range defs {
		names[def.Name] = true
	}
	for _, want := range []string{"browser_act", "chrome_extension", "tasks", "delegate_to_agent", "import_agent_definition_yaml", "classify"} {
		if !names[want] {
			t.Fatalf("expected %s in the server tool set, got %d tools", want, len(defs))
		}
	}
	if violations := tools.ToolDefinitionBudgetViolations(defs); len(violations) > 0 {
		t.Fatalf("tool definitions exceed their prompt budget (description <= %d, description+schema <= %d chars):\n%s",
			tools.MaxToolDescriptionChars, tools.MaxToolDefinitionChars, strings.Join(violations, "\n"))
	}
}

type promptBudgetFixture struct {
	name           string
	maxPrompt      int
	maxTools       int
	prepareSession func(sess *session.Session)
}

func TestComposedSystemPromptBudgets(t *testing.T) {
	projectID := "proj-budget"
	fixtures := []promptBudgetFixture{
		{name: "main agent", maxPrompt: 750, maxTools: 26000, prepareSession: func(sess *session.Session) {
			sess.ProjectID = &projectID
		}},
		{name: "auto read-only", maxPrompt: 700, maxTools: 7000, prepareSession: func(sess *session.Session) {
			sess.ProjectID = &projectID
			sess.Metadata[session.RunModeReadOnlyKey] = true
		}},
		{name: "sub-agent", maxPrompt: 1050, maxTools: 25500, prepareSession: func(sess *session.Session) {
			sess.ProjectID = &projectID
			sess.Metadata["sub_agent_id"] = "coder"
		}},
		{name: "no project", maxPrompt: 650, maxTools: 26000, prepareSession: func(*session.Session) {}},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			server, _ := promptBudgetTestServer(t)
			sess, err := server.sessionManager.Create("build")
			if err != nil {
				t.Fatal(err)
			}
			if sess.Metadata == nil {
				sess.Metadata = map[string]interface{}{}
			}
			fixture.prepareSession(sess)
			snapshot, err := server.ensureSystemPromptSnapshot(sess)
			if err != nil || snapshot == nil {
				t.Fatalf("failed to compose prompt: %v", err)
			}
			var exceeded []string
			if snapshot.CombinedEstimated > fixture.maxPrompt {
				exceeded = append(exceeded, fmt.Sprintf("combined_estimated_tokens %d > budget %d", snapshot.CombinedEstimated, fixture.maxPrompt))
			}
			if snapshot.ToolsEstimated > fixture.maxTools {
				exceeded = append(exceeded, fmt.Sprintf("tools_estimated_tokens %d > budget %d", snapshot.ToolsEstimated, fixture.maxTools))
			}
			if len(exceeded) > 0 {
				t.Fatalf("%s prompt grew past its budget: %s. Trim the growing block or tool, or raise the budget deliberately.\n%s", fixture.name, strings.Join(exceeded, "; "), promptBudgetReport(snapshot))
			}
		})
	}
}

func promptBudgetReport(snapshot *systemPromptSnapshot) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "base=%d combined=%d tools=%d (%d tools)\n", snapshot.BaseEstimated, snapshot.CombinedEstimated, snapshot.ToolsEstimated, len(snapshot.ToolNames))
	for _, block := range snapshot.Blocks {
		if !block.Enabled || block.EstimatedTokens == 0 {
			continue
		}
		label := block.Type
		if value := strings.TrimSpace(block.Value); value != "" && len(value) <= 40 && !strings.Contains(value, "\n") {
			label += " (" + value + ")"
		}
		fmt.Fprintf(&sb, "  %6d  %s\n", block.EstimatedTokens, label)
	}
	return sb.String()
}
