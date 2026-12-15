package tools

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/A2gent/brute/internal/llm"
)

const (
	MaxToolDescriptionChars = 600
	MaxToolDefinitionChars  = 1500
)

type ToolDefinitionBudget struct {
	Description int
	Definition  int
}

var ToolDefinitionBudgetAllowlist = map[string]ToolDefinitionBudget{
	"blender_render":                  {Definition: 1750},
	"circleci_query":                  {Definition: 1750},
	"cloudflare_query":                {Definition: 1750},
	"create_local_docker_agents_bulk": {Definition: 1800},
	"enable_tools":                    {Description: 2000, Definition: 2200},
	"jira_query":                      {Definition: 2200},
	"mcp_manage":                      {Definition: 1850},
	"meshy_generate_3d":               {Definition: 2000},
	"minimax_generate_video":          {Definition: 1850},
	"pipeline":                        {Definition: 2350},
	"recurring_jobs":                  {Definition: 1850},
	"tasks":                           {Definition: 3300},
	"tavily_search":                   {Definition: 1600},
}

func ToolDefinitionChars(def llm.ToolDefinition) (description int, definition int) {
	schema, err := json.Marshal(def.InputSchema)
	if err != nil {
		schema = nil
	}
	return len(def.Description), len(def.Description) + len(schema)
}

func ToolDefinitionBudgetFor(name string) (ToolDefinitionBudget, bool) {
	budget, allowlisted := ToolDefinitionBudgetAllowlist[name]
	if !allowlisted {
		return ToolDefinitionBudget{Description: MaxToolDescriptionChars, Definition: MaxToolDefinitionChars}, false
	}
	if budget.Description < MaxToolDescriptionChars {
		budget.Description = MaxToolDescriptionChars
	}
	if budget.Definition < MaxToolDefinitionChars {
		budget.Definition = MaxToolDefinitionChars
	}
	return budget, true
}

func ToolDefinitionBudgetViolations(defs []llm.ToolDefinition) []string {
	var violations []string
	for _, def := range defs {
		description, definition := ToolDefinitionChars(def)
		budget, allowlisted := ToolDefinitionBudgetFor(def.Name)
		if description > budget.Description {
			violations = append(violations, fmt.Sprintf("%s: description is %d chars, budget %d - keep what it does and when to use it, move usage docs to Manual()", def.Name, description, budget.Description))
		}
		if definition > budget.Definition {
			violations = append(violations, fmt.Sprintf("%s: description+schema is %d chars, budget %d - shorten parameter descriptions or drop rarely needed optional params", def.Name, definition, budget.Definition))
		}
		if allowlisted && description <= MaxToolDescriptionChars && definition <= MaxToolDefinitionChars {
			violations = append(violations, fmt.Sprintf("%s: fits the default budget now (%d/%d chars), remove it from ToolDefinitionBudgetAllowlist", def.Name, description, definition))
		}
	}
	sort.Strings(violations)
	return violations
}
