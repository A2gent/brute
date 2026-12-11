package http

import (
	"net/http"
	"strconv"
	"strings"
)

func (s *Server) handleProjectGitBranchChanges(w http.ResponseWriter, r *http.Request) {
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

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(r.URL.Query().Get("repoPath")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	branchChangesTarget, err := projectGitBranchChangesTargetForBase(targetRepoRoot, strings.TrimSpace(r.URL.Query().Get("baseBranch")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	response := ProjectGitBranchChangesResponse{
		RootFolder:    targetRepoRoot,
		CurrentBranch: branchChangesTarget.CurrentBranch,
		BaseBranch:    branchChangesTarget.BaseBranch,
		Available:     branchChangesTarget.Available,
		Files:         []ProjectGitCommitFile{},
	}
	if !branchChangesTarget.Available {
		s.jsonResponse(w, http.StatusOK, response)
		return
	}

	statusOutput, err := runGitCommandPreserveLeading(targetRepoRoot, "diff", "--name-status", "--find-renames", branchChangesTarget.BaseRef+"...HEAD")
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read branch changed files: "+err.Error())
		return
	}
	statuses := parseProjectGitCommitFileStatuses(statusOutput)

	statsOutput, err := runGitCommandPreserveLeading(targetRepoRoot, "diff", "--numstat", "--find-renames", branchChangesTarget.BaseRef+"...HEAD")
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read branch file stats: "+err.Error())
		return
	}
	response.Files = mergeProjectGitCommitFiles(statuses, statsOutput)
	fillProjectGitNewLines(targetRepoRoot, response.Files)
	s.jsonResponse(w, http.StatusOK, response)
}

// fillProjectGitNewLines sets NewLines (line count at HEAD) so the UI can scale
// change bars relative to file size. Deleted/binary files are skipped (0 lines).
func fillProjectGitNewLines(repoRoot string, files []ProjectGitCommitFile) {
	for i := range files {
		f := &files[i]
		if f.Binary || strings.HasPrefix(f.Status, "D") {
			continue
		}
		content, err := runGitCommandPreserveLeading(repoRoot, "show", "HEAD:"+f.Path)
		if err != nil || content == "" {
			continue
		}
		f.NewLines = strings.Count(content, "\n")
		if !strings.HasSuffix(content, "\n") {
			f.NewLines++
		}
	}
}

func (s *Server) handleProjectGitBranchDiff(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}
	pathParam := strings.TrimSpace(r.URL.Query().Get("path"))
	if pathParam == "" {
		s.errorResponse(w, http.StatusBadRequest, "path is required")
		return
	}

	resolvedRoot, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(r.URL.Query().Get("repoPath")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	branchChangesTarget, err := projectGitBranchChangesTargetForBase(targetRepoRoot, strings.TrimSpace(r.URL.Query().Get("baseBranch")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !branchChangesTarget.Available {
		s.errorResponse(w, http.StatusBadRequest, "Branch changes are available only on feature branches with a master or main branch")
		return
	}

	normalizedPath, err := resolveGitRepoFilePath(targetRepoRoot, pathParam)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	preview, err := runGitCommandPreserveLeading(targetRepoRoot, "diff", "--no-color", "--find-renames", branchChangesTarget.BaseRef+"...HEAD", "--", normalizedPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read branch file diff: "+err.Error())
		return
	}

	response := ProjectGitBranchDiffResponse{
		CurrentBranch: branchChangesTarget.CurrentBranch,
		BaseBranch:    branchChangesTarget.BaseBranch,
		Path:          normalizedPath,
		Preview:       preview,
	}
	// WHY: @pierre/diffs can expand hunk context only when it has both file sides.
	// Triple-dot diffs compare the merge-base, so load blobs from that commit and HEAD.
	if mergeBase, mergeErr := runGitCommand(targetRepoRoot, "merge-base", branchChangesTarget.BaseRef, "HEAD"); mergeErr == nil {
		response.OldContent, response.NewContent = loadGitDiffFileSides(targetRepoRoot, mergeBase, preview, normalizedPath)
	}

	s.jsonResponse(w, http.StatusOK, response)
}

func (s *Server) handleProjectGitHistory(w http.ResponseWriter, r *http.Request) {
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

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(r.URL.Query().Get("repoPath")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.jsonResponse(w, http.StatusOK, ProjectGitHistoryResponse{
			RootFolder:    targetRepoRoot,
			CurrentBranch: "",
			Branches:      []ProjectGitBranch{},
			Commits:       []ProjectGitHistoryCommit{},
		})
		return
	}

	limit := 120
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsedLimit, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsedLimit <= 0 {
			s.errorResponse(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		if parsedLimit > 500 {
			parsedLimit = 500
		}
		limit = parsedLimit
	}

	currentBranch := ""
	if value, branchErr := runGitCommand(targetRepoRoot, "rev-parse", "--abbrev-ref", "HEAD"); branchErr == nil {
		currentBranch = strings.TrimSpace(value)
	}

	if _, headErr := runGitCommand(targetRepoRoot, "rev-parse", "--verify", "--quiet", "HEAD"); headErr != nil {
		if value, symErr := runGitCommand(targetRepoRoot, "symbolic-ref", "--short", "HEAD"); symErr == nil {
			currentBranch = strings.TrimSpace(value)
		}
		s.jsonResponse(w, http.StatusOK, ProjectGitHistoryResponse{
			RootFolder:    targetRepoRoot,
			CurrentBranch: currentBranch,
			Branches:      []ProjectGitBranch{},
			Commits:       []ProjectGitHistoryCommit{},
		})
		return
	}

	branches, err := buildProjectGitBranches(targetRepoRoot, currentBranch)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read git branches: "+err.Error())
		return
	}

	commitsOutput, err := runGitCommandPreserveLeading(
		targetRepoRoot,
		"log",
		"--decorate=short",
		"--date=iso-strict",
		"--pretty=format:%H%x1f%h%x1f%s%x1f%an%x1f%aI%x1f%D%x1f%P%x1f%ae",
		"-n",
		strconv.Itoa(limit),
	)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read git history: "+err.Error())
		return
	}

	commits := parseProjectGitHistoryCommits(commitsOutput, currentBranch)
	s.jsonResponse(w, http.StatusOK, ProjectGitHistoryResponse{
		RootFolder:    targetRepoRoot,
		CurrentBranch: currentBranch,
		Branches:      branches,
		Commits:       commits,
	})
}

func (s *Server) handleProjectGitCommitFiles(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}

	commitHash := strings.TrimSpace(r.URL.Query().Get("commit"))
	if commitHash == "" {
		s.errorResponse(w, http.StatusBadRequest, "commit is required")
		return
	}

	resolvedRoot, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(r.URL.Query().Get("repoPath")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	statusOutput, err := runGitCommandPreserveLeading(targetRepoRoot, "diff-tree", "--no-commit-id", "--name-status", "-r", "--root", commitHash)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read commit files: "+err.Error())
		return
	}
	statuses := parseProjectGitCommitFileStatuses(statusOutput)

	statsOutput, err := runGitCommandPreserveLeading(targetRepoRoot, "show", "--numstat", "--format=", "--no-color", commitHash)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read commit file stats: "+err.Error())
		return
	}
	files := mergeProjectGitCommitFiles(statuses, statsOutput)

	s.jsonResponse(w, http.StatusOK, ProjectGitCommitFilesResponse{
		Commit: commitHash,
		Files:  files,
	})
}

func (s *Server) handleProjectGitCommitDiff(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}

	commitHash := strings.TrimSpace(r.URL.Query().Get("commit"))
	if commitHash == "" {
		s.errorResponse(w, http.StatusBadRequest, "commit is required")
		return
	}

	pathParam := strings.TrimSpace(r.URL.Query().Get("path"))
	if pathParam == "" {
		s.errorResponse(w, http.StatusBadRequest, "path is required")
		return
	}

	resolvedRoot, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	targetRepoRoot, err := resolveProjectGitTargetRoot(resolvedRoot, strings.TrimSpace(r.URL.Query().Get("repoPath")))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if !projectHasGitMetadata(targetRepoRoot) {
		s.errorResponse(w, http.StatusBadRequest, "Target folder does not contain a .git directory")
		return
	}

	normalizedPath, err := resolveGitRepoFilePath(targetRepoRoot, pathParam)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	preview, err := runGitCommandPreserveLeading(targetRepoRoot, "show", "--no-color", "--pretty=format:", commitHash, "--", normalizedPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read commit diff: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, ProjectGitCommitDiffResponse{
		Commit:  commitHash,
		Path:    normalizedPath,
		Preview: preview,
	})
}
