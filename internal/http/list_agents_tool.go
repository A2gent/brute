package http

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/A2gent/brute/internal/tools"
)

type listAgentsTool struct{ server *Server }

func (t *listAgentsTool) Name() string { return "list_agents" }
func (t *listAgentsTool) Description() string {
	return "List configured host/Docker agents and the user's other devices (under devices) available to this session, including stopped agents that start automatically on delegation. No Docker or A2 Registry connection is required. Use the returned ID with delegate_to_agent (for another device, pass device=<name> and agent_id=main for its main agent). For A2 Registry agents use discover_external_agents."
}
func (t *listAgentsTool) Schema() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{"query": map[string]interface{}{"type": "string", "description": "Optional case-insensitive name, ID or description filter."}}}
}
func (t *listAgentsTool) Execute(ctx context.Context, args json.RawMessage) (*tools.Result, error) {
	var params struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}
	projectID := delegationParentProjectID(ctx, t.server)
	entries, err := t.server.enabledDelegationAgents(projectID)
	if err != nil {
		return nil, err
	}
	out := make([]configuredDelegationAgent, 0, len(entries))
	query := strings.ToLower(strings.TrimSpace(params.Query))
	for _, entry := range entries {
		if query == "" || strings.Contains(strings.ToLower(entry.ID+" "+entry.Name+" "+entry.Description), query) {
			out = append(out, entry)
		}
	}
	response := map[string]interface{}{"agents": out}
	if devices := t.server.remoteAgentDevices(); len(devices) > 0 {
		listings := listRemoteDeviceAgents(ctx, devices)
		for i := range listings {
			filtered := listings[i].Agents[:0]
			for _, agent := range listings[i].Agents {
				if query == "" || strings.Contains(strings.ToLower(agent.ID+" "+agent.Name+" "+agent.Description), query) {
					filtered = append(filtered, agent)
				}
			}
			listings[i].Agents = filtered
		}
		response["devices"] = listings
	}
	data, err := json.MarshalIndent(response, "", "  ")
	if err != nil {
		return nil, err
	}
	return &tools.Result{Success: true, Output: string(data)}, nil
}
