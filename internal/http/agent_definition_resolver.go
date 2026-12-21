package http

import (
	"fmt"
	"slices"
	"strings"

	"github.com/A2gent/brute/internal/agentdef"
)

// definitionForUnifiedAgent resolves an agent ID to a definition.
// Precedence: project overlay > stored unified definition > legacy SubAgent > on-disk definition.
// The stored definition is authoritative so an explicit import (e.g. runtime
// host) is never shadowed by a legacy SubAgent that shares its ID.
func (s *Server) definitionForUnifiedAgent(id string, projectID string) (*agentdef.Definition, string, error) {
	return s.definitionByUnifiedAgentID(s.currentAgentID(id, projectID), projectID)
}

func (s *Server) currentAgentID(id string, projectID string) string {
	return firstNonEmpty(s.replacementAgentID(id, projectID), strings.TrimSpace(id))
}

// replacementAgentID finds the agent that lists a renamed ID under `replaces`.
// WHY: loops and stored sessions keep the old ID after an agent is renamed,
// and a leftover stored record of the old agent must not shadow its successor.
func (s *Server) replacementAgentID(id string, projectID string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	dirs := make([]string, 0, 2)
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if project, err := s.store.GetProject(projectID); err == nil {
			dirs = append(dirs, s.resolveScopedProjectAgentDefinitionsDirectory(project))
		}
	}
	settings, _ := s.store.GetSettings()
	dirs = append(dirs, s.resolveGlobalAgentDefinitionsDirectory(settings))
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		items, _ := discoverAgentDefinitionsInDirectory(dir)
		if slices.ContainsFunc(items, func(item discoveredAgentDefinition) bool { return item.ID == id }) {
			return ""
		}
		for _, item := range items {
			if item.Definition != nil && item.ID != id && slices.Contains(item.Definition.Replaces, id) {
				return item.ID
			}
		}
	}
	return ""
}

func (s *Server) definitionByUnifiedAgentID(id string, projectID string) (*agentdef.Definition, string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, "", fmt.Errorf("agent ID is required")
	}

	if item, _ := s.projectAgentItem(projectID, id); item != nil && item.Overlay {
		def, err := s.mergeSharedAgent(item)
		return def, "", err
	}
	record, err := s.store.GetAgentDefinition(id)
	if err == nil && record != nil {
		def, parseErr := agentdef.ParseYAML([]byte(record.DefinitionYAML))
		if parseErr != nil {
			return nil, "", fmt.Errorf("stored agent definition %s is invalid: %w", id, parseErr)
		}
		discoveredProjectID := agentDefinitionRecordProjectID(record)
		if discoveredProjectID == "" {
			discoveredProjectID = stringFromOptional(projectIDFromDefinition(def))
		}
		return def, discoveredProjectID, nil
	}

	if sa, err := s.store.GetSubAgent(id); err == nil && sa != nil {
		def, defErr := agentdef.FromSubAgent(sa)
		if defErr != nil {
			return nil, "", fmt.Errorf("failed to build agent definition from saved agent %s: %w", id, defErr)
		}
		return def, subAgentProjectID(sa), nil
	}

	def, discoveredProjectID, discoverErr := s.discoveredDefinitionForUnifiedAgent(id, projectID)
	if discoverErr != nil {
		return nil, "", fmt.Errorf("agent definition not found: %s", id)
	}
	return def, discoveredProjectID, nil
}
