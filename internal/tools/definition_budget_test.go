package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
	"github.com/A2gent/brute/internal/tools/integrationtools"
)

func budgetTestManager(t *testing.T) *tools.Manager {
	t.Helper()
	workDir := t.TempDir()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	sessions := session.NewManager(store)

	manager := tools.NewManagerWithStore(workDir, store)
	manager.RegisterQuestionTool(sessions)
	manager.RegisterSessionTaskProgressTool(sessions)
	manager.RegisterSQLQueryTool(store)
	manager.Register(tools.NewArchivedSessionsTool(store, sessions))
	manager.Register(tools.NewClassifyTool(workDir, nil))
	manager.Register(tools.NewRelevanceGateTool(workDir, nil))
	manager.Register(tools.NewEnableToolsTool())
	integrationtools.Register(manager, store, speechcache.New(0), sessions)

	manager.Register(integrationtools.NewBrowserActTool(integrationtools.NewBrowserChromeTool(workDir), nil))
	manager.Register(integrationtools.NewOpenAIGenerateImageTool(config.DefaultConfig(), workDir))
	for _, name := range []string{"fetch_url", "tavily_search", "exa_search", "brave_search_query"} {
		if source, ok := manager.Get(name); ok {
			manager.Register(integrationtools.NewWebRelevanceTool(source, nil, integrationtools.WebRelevanceOptions{Enabled: true}))
		}
	}
	return manager
}

func TestToolDefinitionsStayWithinBudget(t *testing.T) {
	defs := budgetTestManager(t).GetDefinitions()
	if len(defs) < 60 {
		t.Fatalf("expected the full tool catalog, got %d tools", len(defs))
	}
	if violations := tools.ToolDefinitionBudgetViolations(defs); len(violations) > 0 {
		t.Fatalf("tool definitions exceed their prompt budget (description <= %d, description+schema <= %d chars):\n%s",
			tools.MaxToolDescriptionChars, tools.MaxToolDefinitionChars, strings.Join(violations, "\n"))
	}
}

func TestToolDefinitionBudgetCatchesNewBloat(t *testing.T) {
	bloated := llm.ToolDefinition{
		Name:        "new_bloated_tool",
		Description: strings.Repeat("x", tools.MaxToolDescriptionChars+1),
		InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"p": map[string]interface{}{"type": "string", "description": strings.Repeat("y", tools.MaxToolDefinitionChars)}}},
	}
	violations := tools.ToolDefinitionBudgetViolations([]llm.ToolDefinition{bloated})
	if len(violations) != 2 {
		t.Fatalf("expected description and schema violations, got %v", violations)
	}

	for name, budget := range tools.ToolDefinitionBudgetAllowlist {
		grown := llm.ToolDefinition{Name: name, Description: strings.Repeat("x", budget.Definition+1)}
		if len(tools.ToolDefinitionBudgetViolations([]llm.ToolDefinition{grown})) == 0 {
			t.Fatalf("allowlisted %s must still fail when it grows past its recorded budget", name)
		}
	}

	small := llm.ToolDefinition{Name: "tasks", Description: "tiny"}
	if _, listed := tools.ToolDefinitionBudgetAllowlist["tasks"]; listed {
		if violations := tools.ToolDefinitionBudgetViolations([]llm.ToolDefinition{small}); len(violations) != 1 || !strings.Contains(violations[0], "remove it from ToolDefinitionBudgetAllowlist") {
			t.Fatalf("expected a stale allowlist entry to be reported, got %v", violations)
		}
	}
}

func TestManShowsMovedUsageDocs(t *testing.T) {
	manager := budgetTestManager(t)
	for _, name := range []string{"browser_chrome", "browser_act", "pipeline", "question", "show_html", "suggest_session", "suggest_git_commit"} {
		if manager.Manual(name) == "" {
			t.Fatalf("%s must keep its detailed usage reachable through man", name)
		}
	}
	man, _ := manager.Get("man")
	result, err := man.Execute(context.Background(), json.RawMessage(`{"tool":"question"}`))
	if err != nil || !result.Success || !strings.Contains(result.Output, "## Usage\n"+manager.Manual("question")) || !strings.Contains(result.Output, "## Input schema") {
		t.Fatalf("man must render the usage section before the schema, got: %v %+v", err, result)
	}
}
