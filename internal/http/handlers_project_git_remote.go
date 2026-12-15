package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/A2gent/brute/internal/logging"
)

func (s *Server) handleProjectGitPush(w http.ResponseWriter, r *http.Request) {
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

	var req ProjectGitPushRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(req.RepoPath))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	pushArgs := []string{"push"}
	if req.ForceWithLease {
		pushArgs = append(pushArgs, "--force-with-lease")
	}
	progressKey := projectGitProgressKey(targetRepoRoot)
	defer startArchiveProgress(progressKey)()
	output, err := runGitLogged(progressKey, targetRepoRoot, pushArgs...)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "no upstream branch") || strings.Contains(lower, "has no upstream branch") {
			branchName, branchErr := runGitCommand(targetRepoRoot, "rev-parse", "--abbrev-ref", "HEAD")
			if branchErr != nil {
				s.errorResponse(w, http.StatusBadRequest, "Push failed (no upstream), and current branch could not be detected: "+branchErr.Error())
				return
			}
			branch := strings.TrimSpace(branchName)
			if branch == "" || branch == "HEAD" {
				s.errorResponse(w, http.StatusBadRequest, "Push failed: no upstream branch and current branch is detached")
				return
			}
			output, err = runGitLogged(progressKey, targetRepoRoot, append(pushArgs, "--set-upstream", "origin", branch)...)
			if err != nil {
				s.errorResponse(w, http.StatusBadRequest, "Failed to push with upstream setup: "+err.Error())
				return
			}
			s.jsonResponse(w, http.StatusOK, ProjectGitPushResponse{Output: output})
			return
		}
		s.errorResponse(w, http.StatusBadRequest, "Failed to push: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, ProjectGitPushResponse{Output: output})
}

func (s *Server) handleProjectGitPull(w http.ResponseWriter, r *http.Request) {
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

	var req ProjectGitPullRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(req.RepoPath))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	strategy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("strategy")))
	args := []string{"pull"}
	switch strategy {
	case "", "auto":
		// default git pull strategy (respect repo config)
	case "rebase":
		args = append(args, "--rebase")
	case "ff-only":
		args = append(args, "--ff-only")
	case "merge":
		args = append(args, "--no-rebase")
	default:
		s.errorResponse(w, http.StatusBadRequest, "Unsupported pull strategy")
		return
	}

	output, err := runGitCommand(targetRepoRoot, args...)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to pull: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, ProjectGitPullResponse{Output: output})
}

func (s *Server) handleProjectGitCheckout(w http.ResponseWriter, r *http.Request) {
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

	var req ProjectGitCheckoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		s.errorResponse(w, http.StatusBadRequest, "branch is required")
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(req.RepoPath))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	args := []string{"checkout", branch}
	if req.Create {
		args = []string{"checkout", "-b", branch}
	}
	remotePrefix := "remotes/"
	if !req.Create && strings.HasPrefix(branch, remotePrefix) {
		args = []string{"checkout", "--track", strings.TrimPrefix(branch, remotePrefix)}
	} else if slashIndex := strings.Index(branch, "/"); slashIndex > 0 {
		remoteName := branch[:slashIndex]
		localName := branch[slashIndex+1:]
		if remoteName != "" && localName != "" {
			if _, err := runGitCommand(targetRepoRoot, "rev-parse", "--verify", "refs/remotes/"+branch); err == nil {
				if _, localErr := runGitCommand(targetRepoRoot, "rev-parse", "--verify", "refs/heads/"+localName); localErr != nil {
					args = []string{"checkout", "--track", branch}
				}
			}
		}
	}

	if !req.Create {
		if err := releaseBranchFromOtherWorktree(targetRepoRoot, branch); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Failed to release branch from worktree: "+err.Error())
			return
		}
	}

	output, err := runGitCommand(targetRepoRoot, args...)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to checkout branch: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, ProjectGitPullResponse{Output: output})
}

// Git refuses to check out a branch that another worktree holds, so that worktree
// is switched to a detached HEAD on the same commit, keeping its files untouched.
func releaseBranchFromOtherWorktree(repoRoot, branch string) error {
	list, err := runGitCommand(repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil
	}
	currentRoot, _ := filepath.EvalSymlinks(repoRoot)
	worktreePath := ""
	for _, line := range strings.Split(list, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			worktreePath = path
			continue
		}
		if strings.TrimPrefix(line, "branch ") != "refs/heads/"+branch || worktreePath == "" {
			continue
		}
		if resolved, _ := filepath.EvalSymlinks(worktreePath); resolved == currentRoot {
			return nil
		}
		_, err := runGitCommand(worktreePath, "checkout", "--detach")
		return err
	}
	return nil
}

func (s *Server) handleProjectGitMerge(w http.ResponseWriter, r *http.Request) {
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

	var req ProjectGitMergeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		s.errorResponse(w, http.StatusBadRequest, "branch is required")
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(req.RepoPath))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	currentBranch, err := runGitCommand(targetRepoRoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read current branch: "+err.Error())
		return
	}
	current := strings.TrimSpace(currentBranch)
	if current != "" && current != "HEAD" && current == branch {
		s.errorResponse(w, http.StatusBadRequest, "Cannot merge the current branch into itself")
		return
	}

	output, err := runGitCommand(targetRepoRoot, "merge", branch)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to merge "+branch+": "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, ProjectGitPullResponse{Output: output})
}

func (s *Server) handleProjectGitInit(w http.ResponseWriter, r *http.Request) {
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

	var req ProjectGitInitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(req.RepoPath))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusConflict, "Target folder is already a Git repository")
		return
	}

	if _, err := runGitCommand(targetRepoRoot, "init"); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to initialize git repository: "+err.Error())
		return
	}
	// Ensure first push can auto-establish upstream for new branches.
	if _, err := runGitCommand(targetRepoRoot, "config", "push.autoSetupRemote", "true"); err != nil {
		logging.Warn("Failed to set push.autoSetupRemote for %s: %v", targetRepoRoot, err)
	}

	remoteURL := strings.TrimSpace(req.RemoteURL)
	if remoteURL != "" {
		if _, err := runGitCommand(targetRepoRoot, "remote", "add", "origin", remoteURL); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Repository initialized, but failed to add remote origin: "+err.Error())
			return
		}
	}

	s.jsonResponse(w, http.StatusOK, ProjectGitInitResponse{
		RootFolder: targetRepoRoot,
		HasGit:     true,
		RemoteURL:  remoteURL,
	})
}
