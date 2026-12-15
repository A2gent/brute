package http

import (
	"net/http"
	"strings"
)

func projectGitProgressKey(repoRoot string) string {
	return "git:" + repoRoot
}

// handleProjectGitProgress returns the live output of a running commit or push,
// which can take minutes when the repository has pre-commit or pre-push hooks.
func (s *Server) handleProjectGitProgress(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}
	resolvedRoot, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	repoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(r.URL.Query().Get("repoPath")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.writeProgressLog(w, projectGitProgressKey(repoRoot))
}
