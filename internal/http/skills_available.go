package http

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/A2gent/brute/internal/logging"
)

type availableSkill struct {
	Command     string `json:"command"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path"`
}

func skillCommand(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(name)), "-")
}

func (s *Server) handleListAvailableSkills(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.GetSettings()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to get settings: "+err.Error())
		return
	}
	sources := []map[string]string{settings}
	if agentID := strings.TrimSpace(r.URL.Query().Get("agent_id")); agentID != "" {
		def, _, err := s.definitionForUnifiedAgent(agentID, strings.TrimSpace(r.URL.Query().Get("project_id")))
		if err != nil {
			s.errorResponse(w, http.StatusNotFound, err.Error())
			return
		}
		sources = nil
		for _, dir := range []string{def.Local.DefinitionDir, def.Local.OverlayDir} {
			if skillsDir := filepath.Join(dir, "skills"); dir != "" && directoryExists(skillsDir) {
				sources = append(sources, map[string]string{skillsFolderSettingKey: skillsDir})
			}
		}
	}

	available := make([]availableSkill, 0)
	seen := make(map[string]struct{})
	for _, source := range sources {
		_, _, loaded, loadErr := s.loadEnabledMarkdownSkills(source)
		if loadErr != "" {
			logging.Debug("Available skills: %s", loadErr)
		}
		for _, skill := range loaded {
			command := skillCommand(skill.Name)
			if _, exists := seen[command]; exists || command == "" {
				continue
			}
			seen[command] = struct{}{}
			available = append(available, availableSkill{
				Command:     command,
				Name:        skill.Name,
				Description: skill.Description,
				Path:        skill.Path,
			})
		}
	}
	s.jsonResponse(w, http.StatusOK, map[string]any{"skills": available})
}
