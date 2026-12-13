package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/go-chi/chi/v5"
)

var sharedAgentID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func (s *Server) projectAgentItem(projectID, id string) (*discoveredAgentDefinition, string) {
	if strings.TrimSpace(projectID) == "" {
		return nil, ""
	}
	project, err := s.store.GetProject(strings.TrimSpace(projectID))
	if err != nil {
		return nil, ""
	}
	dir := s.resolveScopedProjectAgentDefinitionsDirectory(project)
	item, _ := discoveredAgentDefinitionByIDInDirectory(id, dir)
	return item, dir
}

func (s *Server) sharedAgentBase(id string) (*agentdef.Definition, error) {
	if record, err := s.store.GetAgentDefinition(id); err == nil && record != nil && agentDefinitionRecordProjectID(record) == "" {
		def, err := agentdef.ParseYAML([]byte(record.DefinitionYAML))
		if err != nil {
			return nil, err
		}
		if def.Extends == "" && projectIDFromDefinition(def) == nil {
			if err := applyResolvedAgentDefinitionSystemPrompt(def); err != nil {
				return nil, err
			}
			return def, nil
		}
	}
	settings, _ := s.store.GetSettings()
	def, projectID, err := discoveredDefinitionByIDInDirectory(id, s.resolveGlobalAgentDefinitionsDirectory(settings))
	if err != nil || projectID != "" {
		return nil, fmt.Errorf("shared agent %s not found", id)
	}
	return def, nil
}

func (s *Server) mergeSharedAgent(item *discoveredAgentDefinition) (*agentdef.Definition, error) {
	base, err := s.sharedAgentBase(item.ID)
	if err != nil {
		return nil, err
	}
	return agentdef.ApplyOverlay(base, item.Definition, item.DefinitionDir), nil
}

func (s *Server) openProjectCatalogRoot(projectID, dir string) (*os.Root, string, error) {
	project, err := s.store.GetProject(projectID)
	if err != nil || project.Folder == nil {
		return nil, "", fmt.Errorf("project folder unavailable")
	}
	base, err := filepath.Abs(*project.Folder)
	if err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(base, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, "", fmt.Errorf("invalid project catalog")
	}
	root, err := os.OpenRoot(base)
	return root, rel, err
}

func (s *Server) handleAttachSharedAgent(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	var body struct {
		ID string `json:"agent_id"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || !sharedAgentID.MatchString(body.ID) {
		s.errorResponse(w, http.StatusBadRequest, "Invalid agent_id")
		return
	}
	item, dir := s.projectAgentItem(projectID, body.ID)
	if dir == "" {
		s.errorResponse(w, http.StatusNotFound, "Project folder not found")
		return
	}
	if item != nil {
		s.errorResponse(w, http.StatusConflict, "Project agent already exists")
		return
	}
	if _, err := s.sharedAgentBase(body.ID); err != nil {
		s.errorResponse(w, http.StatusNotFound, err.Error())
		return
	}
	root, catalog, err := s.openProjectCatalogRoot(projectID, dir)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	defer root.Close()
	if err := root.MkdirAll(catalog, 0755); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	folder := filepath.Join(catalog, body.ID)
	if err := root.Mkdir(folder, 0755); err != nil {
		if os.IsExist(err) {
			s.errorResponse(w, http.StatusConflict, "Project agent folder already exists")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := root.WriteFile(filepath.Join(folder, "agent.yaml"), []byte("version: \"1\"\nextends: "+body.ID+"\n"), 0644); err != nil {
		root.Remove(folder)
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.publishProjectResourcesChanged("agents", projectID)
	s.jsonResponse(w, http.StatusCreated, map[string]any{"agent_id": body.ID, "shared": true})
}

func (s *Server) handleProjectAgentDetach(w http.ResponseWriter, projectID, id string) bool {
	item, dir := s.projectAgentItem(projectID, id)
	if item != nil && item.Overlay {
		root, catalog, err := s.openProjectCatalogRoot(projectID, dir)
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, err.Error())
			return true
		}
		defer root.Close()
		if item.DefinitionDir == dir {
			err = root.Remove(filepath.Join(catalog, filepath.Base(item.ConfigPath)))
		} else {
			err = root.RemoveAll(filepath.Join(catalog, filepath.Base(item.DefinitionDir)))
		}
		if err != nil {
			s.errorResponse(w, http.StatusInternalServerError, err.Error())
			return true
		}
		s.publishProjectResourcesChanged("agents", projectID)
		s.jsonResponse(w, http.StatusOK, map[string]any{"deleted": true, "detached": true, "removed_containers": []string{}})
		return true
	}
	if record, err := s.store.GetAgentDefinition(id); err == nil && record != nil {
		def, err := agentdef.ParseYAML([]byte(record.DefinitionYAML))
		owner := agentDefinitionRecordProjectID(record)
		if owner == "" {
			owner = stringFromOptional(projectIDFromDefinition(def))
		}
		settings, _ := s.store.GetSettings()
		if err == nil && storedAgentDefinitionMatchesProjectFilter(record, def, owner, projectID, true, s.resolveGlobalAgentDefinitionsDirectory(settings), dir) {
			return false
		}
	} else if item != nil && (item.ProjectID == "" || item.ProjectID == projectID) {
		return false
	}
	s.errorResponse(w, http.StatusNotFound, "Project agent not found")
	return true
}
