package http

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleProjectGitCheckoutTakesBranchFromOtherWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}

	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)
	worktreeDir := filepath.Join(t.TempDir(), "wt")
	runGitForMindTest(t, repoDir, "worktree", "add", "-b", "feature/wt", worktreeDir)
	writeGitTestFile(t, worktreeDir, "draft.txt", "uncommitted\n")

	target := "/projects/git/checkout?projectID=" + url.QueryEscape(projectID)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"branch":"feature/wt"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected checkout to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	if current, _ := runGitCommand(repoDir, "rev-parse", "--abbrev-ref", "HEAD"); current != "feature/wt" {
		t.Fatalf("expected main repo on feature/wt, got %q", current)
	}
	if wtHead, _ := runGitCommand(worktreeDir, "rev-parse", "--abbrev-ref", "HEAD"); wtHead != "HEAD" {
		t.Fatalf("expected worktree to be detached, got %q", wtHead)
	}
	if _, err := exec.Command("test", "-f", filepath.Join(worktreeDir, "draft.txt")).Output(); err != nil {
		t.Fatalf("expected worktree files to be kept: %v", err)
	}
}
