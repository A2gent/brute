package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/A2gent/brute/internal/logging"
)

type ProjectGitLocalBranch struct {
	Name         string `json:"name"`
	Head         string `json:"head"`
	Current      bool   `json:"current"`
	Base         bool   `json:"base"`
	Merged       bool   `json:"merged"`
	Upstream     string `json:"upstream,omitempty"`
	UpstreamGone bool   `json:"upstream_gone"`
	Ahead        int    `json:"ahead"`
	Behind       int    `json:"behind"`
	WorktreePath string `json:"worktree_path,omitempty"`
	UpdatedAt    string `json:"updated_at"`
	UpdatedAgo   string `json:"updated_ago"`
	Author       string `json:"author"`
	Subject      string `json:"subject"`
}

type ProjectGitLocalBranchesResponse struct {
	BaseBranch string                  `json:"base_branch"`
	Branches   []ProjectGitLocalBranch `json:"branches"`
}

type ProjectGitBranchDeletion struct {
	Name string `json:"name"`
	Head string `json:"head"`
}

type ProjectGitDeleteBranchesRequest struct {
	RepoPath string                     `json:"repo_path,omitempty"`
	Branches []ProjectGitBranchDeletion `json:"branches"`
}

type ProjectGitBranchDeletionFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

type ProjectGitDeleteBranchesResponse struct {
	Deleted []string                          `json:"deleted"`
	Failed  []ProjectGitBranchDeletionFailure `json:"failed"`
}

func (s *Server) handleListProjectGitLocalBranches(w http.ResponseWriter, r *http.Request) {
	repoRoot, ok := s.resolveProjectGitBranchesRoot(w, r, r.URL.Query().Get("repoPath"))
	if !ok {
		return
	}
	base, branches, err := listProjectGitLocalBranches(repoRoot)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to list branches: "+err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, ProjectGitLocalBranchesResponse{BaseBranch: base, Branches: branches})
}

func (s *Server) handleDeleteProjectGitLocalBranches(w http.ResponseWriter, r *http.Request) {
	var req ProjectGitDeleteBranchesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	if len(req.Branches) == 0 {
		s.errorResponse(w, http.StatusBadRequest, "branches are required")
		return
	}
	repoRoot, ok := s.resolveProjectGitBranchesRoot(w, r, req.RepoPath)
	if !ok {
		return
	}
	_, branches, err := listProjectGitLocalBranches(repoRoot)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to list branches: "+err.Error())
		return
	}
	byName := make(map[string]ProjectGitLocalBranch, len(branches))
	for _, branch := range branches {
		byName[branch.Name] = branch
	}

	response := ProjectGitDeleteBranchesResponse{Deleted: []string{}, Failed: []ProjectGitBranchDeletionFailure{}}
	for _, target := range req.Branches {
		if reason := deleteProjectGitLocalBranch(repoRoot, byName, target); reason != "" {
			response.Failed = append(response.Failed, ProjectGitBranchDeletionFailure{Name: target.Name, Error: reason})
			continue
		}
		logging.Info("Deleted local git branch: repo=%s branch=%s head=%s", repoRoot, target.Name, target.Head)
		response.Deleted = append(response.Deleted, target.Name)
	}
	s.jsonResponse(w, http.StatusOK, response)
}

// WHY: -D skips git's own merged check, so the caller must name the commit the user saw;
// a branch that gained commits after the list was loaded is kept.
func deleteProjectGitLocalBranch(repoRoot string, byName map[string]ProjectGitLocalBranch, target ProjectGitBranchDeletion) string {
	branch, exists := byName[target.Name]
	switch {
	case !exists:
		return "branch not found"
	case branch.Base:
		return "base branch cannot be deleted"
	case branch.Current:
		return "current branch cannot be deleted"
	case branch.WorktreePath != "":
		return "checked out in " + branch.WorktreePath
	}
	if head, err := runGitCommand(repoRoot, "rev-parse", "--verify", "refs/heads/"+branch.Name); err != nil || head != target.Head {
		return "branch has changed since the list was loaded"
	}
	if _, err := runGitCommand(repoRoot, "branch", "-D", "--", branch.Name); err != nil {
		return err.Error()
	}
	return ""
}

func (s *Server) resolveProjectGitBranchesRoot(w http.ResponseWriter, r *http.Request, repoPath string) (string, bool) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return "", false
	}
	projectRoot, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return "", false
	}
	repoRoot, err := resolveProjectGitTargetRoot(projectRoot, repoPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return "", false
	}
	if !projectHasGitMetadata(repoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return "", false
	}
	return repoRoot, true
}

func listProjectGitLocalBranches(repoRoot string) (string, []ProjectGitLocalBranch, error) {
	bases, baseRefs := projectGitBaseBranches(repoRoot)
	merged := map[string]bool{}
	for _, ref := range baseRefs {
		output, err := runGitCommand(repoRoot, "for-each-ref", "--merged", ref, "--format=%(refname:lstrip=2)", "refs/heads")
		if err != nil {
			return "", nil, err
		}
		for _, name := range strings.Split(output, "\n") {
			merged[name] = true
		}
	}

	fields := []string{
		"%(refname:lstrip=2)", "%(objectname)", "%(HEAD)", "%(upstream:short)", "%(upstream:track)", "%(worktreepath)",
		"%(committerdate:iso-strict)", "%(committerdate:relative)", "%(authorname)", "%(contents:subject)",
	}
	output, err := runGitCommandPreserveLeading(
		repoRoot, "for-each-ref", "--sort=committerdate", "--format="+strings.Join(fields, "%1f"), "refs/heads",
	)
	if err != nil {
		return "", nil, err
	}
	branches := []ProjectGitLocalBranch{}
	for _, line := range strings.Split(output, "\n") {
		parts := strings.SplitN(line, "\x1f", len(fields))
		if len(parts) < len(fields) {
			continue
		}
		ahead, behind := parseGitAheadBehind(parts[4])
		branches = append(branches, ProjectGitLocalBranch{
			Name:         parts[0],
			Head:         parts[1],
			Current:      parts[2] == "*",
			Base:         parts[0] == "master" || parts[0] == "main" || slices.Contains(bases, parts[0]),
			Merged:       merged[parts[0]],
			Upstream:     parts[3],
			UpstreamGone: parts[4] == "[gone]",
			Ahead:        ahead,
			Behind:       behind,
			WorktreePath: parts[5],
			UpdatedAt:    parts[6],
			UpdatedAgo:   parts[7],
			Author:       parts[8],
			Subject:      parts[9],
		})
	}
	return strings.Join(bases, ", "), branches, nil
}

// WHY: without origin/HEAD it is unknown whether master or main is the live trunk, so both count.
func projectGitBaseBranches(repoRoot string) ([]string, []string) {
	if head, err := runGitCommand(repoRoot, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		name := strings.TrimPrefix(head, "refs/remotes/origin/")
		if refs := existingProjectGitBranchRefs(repoRoot, name); len(refs) > 0 {
			return []string{name}, refs
		}
	}
	names, refs := []string{}, []string{}
	for _, name := range []string{"master", "main"} {
		if found := existingProjectGitBranchRefs(repoRoot, name); len(found) > 0 {
			names = append(names, name)
			refs = append(refs, found...)
		}
	}
	return names, refs
}

func existingProjectGitBranchRefs(repoRoot string, name string) []string {
	refs := []string{}
	for _, ref := range []string{"refs/heads/" + name, "refs/remotes/origin/" + name} {
		if _, err := runGitCommand(repoRoot, "show-ref", "--verify", "--quiet", ref); err == nil {
			refs = append(refs, ref)
		}
	}
	return refs
}
