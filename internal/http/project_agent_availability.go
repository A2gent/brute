package http

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/A2gent/brute/internal/logging"
)

// Stores the disabled IDs rather than the enabled ones, so newly added agents stay available by default.
const projectDisabledAgentsKey = "disabled_agents"

type projectAgentAvailability struct {
	configuredDelegationAgent
	ProjectOnly bool `json:"project_only"`
	Enabled     bool `json:"enabled"`
}

func (s *Server) projectDisabledAgents(projectID string) map[string]bool {
	disabled := map[string]bool{}
	if projectID == "" {
		return disabled
	}
	project, err := s.store.GetProject(projectID)
	if err != nil {
		return disabled
	}
	raw := strings.TrimSpace(project.Settings[projectDisabledAgentsKey])
	if raw == "" {
		return disabled
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		logging.Warn("Ignoring invalid %s setting of project %s: %v", projectDisabledAgentsKey, projectID, err)
		return disabled
	}
	for _, id := range ids {
		disabled[id] = true
	}
	return disabled
}

// enabledDelegationAgents is what the model is told about. An explicit user
// @mention still reaches a disabled agent through configuredDelegationAgents.
func (s *Server) enabledDelegationAgents(projectID string) ([]configuredDelegationAgent, error) {
	agents, err := s.configuredDelegationAgents(projectID)
	if err != nil {
		return nil, err
	}
	disabled := s.projectDisabledAgents(projectID)
	enabled := make([]configuredDelegationAgent, 0, len(agents))
	for _, agent := range agents {
		if !disabled[agent.ID] {
			enabled = append(enabled, agent)
		}
	}
	return enabled, nil
}

func (s *Server) handleListProjectAgentAvailability(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	if _, err := s.store.GetProject(projectID); err != nil {
		s.errorResponse(w, http.StatusNotFound, "Project not found: "+err.Error())
		return
	}
	agents, err := s.configuredDelegationAgents(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to list agents: "+err.Error())
		return
	}
	disabled := s.projectDisabledAgents(projectID)
	out := make([]projectAgentAvailability, 0, len(agents))
	for _, agent := range agents {
		out = append(out, projectAgentAvailability{
			configuredDelegationAgent: agent,
			ProjectOnly:               agent.Scope == projectID,
			Enabled:                   !disabled[agent.ID],
		})
	}
	s.jsonResponse(w, http.StatusOK, out)
}
