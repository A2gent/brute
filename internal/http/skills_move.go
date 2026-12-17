package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/skills"
)

type skillMoveResponse struct {
	Path      string `json:"path"`
	AgentBusy bool   `json:"agent_busy"`
}

// installedSkillTarget validates a general skill path and returns what has to be
// moved or removed: the package folder for <skill>/SKILL.md, else the single file.
func (s *Server) installedSkillTarget(skillPath string) (string, error) {
	if strings.TrimSpace(skillPath) == "" {
		return "", errors.New("skill_path is required")
	}
	settings, err := s.store.GetSettings()
	if err != nil {
		return "", fmt.Errorf("failed to get settings: %w", err)
	}
	folder := s.getSkillsFolder(settings)
	if folder == "" {
		return "", errors.New("skills folder is not configured")
	}
	resolvedFolder, err := filepath.Abs(folder)
	if err != nil {
		return "", errors.New("invalid skills folder path")
	}
	resolvedPath, err := filepath.Abs(skillPath)
	if err != nil {
		return "", errors.New("invalid skill path")
	}
	if _, ok := skills.DiscoverableSkillRelativePath(resolvedFolder, resolvedPath); !ok {
		return "", errors.New("path is not a discoverable skill in the skills folder")
	}
	if skills.IsPackagedSkillManifest(resolvedFolder, resolvedPath) {
		return filepath.Dir(resolvedPath), nil
	}
	return resolvedPath, nil
}

func (s *Server) handleMoveSkill(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SkillPath string `json:"skill_path"`
		AgentID   string `json:"agent_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	source, err := s.installedSkillTarget(req.SkillPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	agentID, skillsDir, status, err := s.agentSkillsFolder(req.AgentID)
	if err != nil {
		s.errorResponse(w, status, err.Error())
		return
	}

	target := filepath.Join(skillsDir, filepath.Base(source))
	if _, err := os.Lstat(target); err == nil {
		s.errorResponse(w, http.StatusConflict, fmt.Sprintf("Agent already has a skill at %s", target))
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to check agent skills: "+err.Error())
		return
	}
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to create agent skills folder: "+err.Error())
		return
	}
	if err := os.Rename(source, target); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to move skill: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, skillMoveResponse{Path: target, AgentBusy: s.refreshAgentSkills(r.Context(), agentID)})
}

func (s *Server) agentSkillsFolder(id string) (agentID, folder string, errorStatus int, err error) {
	def, _, err := s.definitionForUnifiedAgent(id, "")
	if err != nil {
		return "", "", http.StatusNotFound, err
	}
	agentDir := strings.TrimSpace(def.Local.DefinitionDir)
	if agentDir == "" || !directoryExists(agentDir) {
		return "", "", http.StatusBadRequest, errors.New("Agent has no local folder for skills")
	}
	return def.Agent.ID, filepath.Join(agentDir, "skills"), 0, nil
}

func (s *Server) refreshAgentSkills(ctx context.Context, agentID string) (busy bool) {
	busy = s.stopIdleAgentRuntimes(ctx, agentID)
	s.publishProjectResourcesChanged("agents", "")
	return busy
}

// stopIdleAgentRuntimes lets the next delegation start the agent with fresh skills,
// because a runtime, even a stopped container, keeps the prompt it was created
// with. Runtimes that are working are left alone and reported as busy.
func (s *Server) stopIdleAgentRuntimes(ctx context.Context, defID string) bool {
	agents := s.hostRuntime.list()
	if containers, err := listLocalBruteContainers(ctx); err == nil {
		agents = append(agents, containers...)
	} else {
		logging.Warn("Failed to list containers for agent %s: %v", defID, err)
	}
	for _, agent := range agents {
		if !agent.Running || agent.Labels[dockerRuntimeAgentDefLabelKey] != defID {
			continue
		}
		if running, known := countRunningSessions(ctx, agent.APIURL); !known || running > 0 {
			return true
		}
	}
	s.removeManagedContainersForAgentDefinition(ctx, defID, "")
	return false
}
