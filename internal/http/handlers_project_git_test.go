package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleProjectGitUnstageFileUnstagesRemovedDirectoryRecursively(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}

	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)

	folderPath := filepath.Join(repoDir, "large-folder")
	if err := os.MkdirAll(folderPath, 0o755); err != nil {
		t.Fatalf("failed to create staged folder: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folderPath, "one.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatalf("failed to write first staged file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folderPath, "two.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatalf("failed to write second staged file: %v", err)
	}
	runGitForMindTest(t, repoDir, "add", "--", "large-folder")
	if err := os.RemoveAll(folderPath); err != nil {
		t.Fatalf("failed to move staged folder out of repository: %v", err)
	}

	target := "/projects/git/unstage?projectID=" + url.QueryEscape(projectID)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"path":"large-folder"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected directory unstage to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	status, err := runGitCommandPreserveLeading(repoDir, "status", "--porcelain=v1")
	if err != nil {
		t.Fatalf("failed to read git status: %v", err)
	}
	if strings.TrimSpace(status) != "" {
		t.Fatalf("expected removed staged directory to disappear from git status, got %q", status)
	}
}

func TestHandleProjectGitCommitNoVerifySkipsHooks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}

	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)

	// A hook that always fails: only --no-verify can create a commit while it is installed.
	hookPath := filepath.Join(repoDir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("failed to write pre-commit hook: %v", err)
	}
	writeGitTestFile(t, repoDir, "note.txt", "note\n")
	runGitForMindTest(t, repoDir, "add", "--", "note.txt")

	commitRequest := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/projects/git/commit?projectID="+url.QueryEscape(projectID), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, req)
		return rec
	}

	if rec := commitRequest(`{"message":"blocked by hook"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected hook-blocked commit to fail, got %d: %s", rec.Code, rec.Body.String())
	}

	rec := commitRequest(`{"message":"skip hooks","no_verify":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected no-verify commit to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectGitPushForceWithLease(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}

	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)

	remoteDir := t.TempDir()
	runGitForMindTest(t, remoteDir, "init", "--bare")
	runGitForMindTest(t, repoDir, "remote", "add", "origin", remoteDir)
	writeGitTestFile(t, repoDir, "note.txt", "one\n")
	runGitForMindTest(t, repoDir, "add", "--", "note.txt")
	runGitForMindTest(t, repoDir, "commit", "-m", "first")
	runGitForMindTest(t, repoDir, "push", "--set-upstream", "origin", "HEAD")
	runGitForMindTest(t, repoDir, "commit", "--amend", "-m", "rewritten")

	pushRequest := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/projects/git/push?projectID="+url.QueryEscape(projectID), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, req)
		return rec
	}

	if rec := pushRequest(`{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected non-fast-forward push to fail, got %d: %s", rec.Code, rec.Body.String())
	}

	rec := pushRequest(`{"force_with_lease":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected force-with-lease push to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	subject, err := runGitCommand(remoteDir, "log", "-1", "--format=%s", "--all")
	if err != nil {
		t.Fatalf("failed to read remote log: %v", err)
	}
	if subject != "rewritten" {
		t.Fatalf("expected remote to contain rewritten commit, got %q", subject)
	}

	otherDir := filepath.Join(t.TempDir(), "other")
	branch, err := runGitCommand(repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatalf("failed to read branch: %v", err)
	}
	runGitForMindTest(t, repoDir, "clone", "--branch", branch, remoteDir, otherDir)
	runGitForMindTest(t, otherDir, "-c", "user.name=Other", "-c", "user.email=other@example.com", "commit", "--allow-empty", "-m", "someone else")
	runGitForMindTest(t, otherDir, "push")
	runGitForMindTest(t, repoDir, "commit", "--amend", "-m", "rewritten again")

	if rec := pushRequest(`{"force_with_lease":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected stale lease to reject push, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectGitHistoryEmptyRepositoryReturnsNoCommits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}

	server, projectID, repoDir := newProjectFileTestServer(t)
	runGitForMindTest(t, repoDir, "init")

	req := httptest.NewRequest(http.MethodGet, "/projects/git/history?projectID="+url.QueryEscape(projectID), nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected empty repository history to succeed, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp ProjectGitHistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Commits) != 0 {
		t.Fatalf("expected no commits, got %d", len(resp.Commits))
	}
	if resp.CurrentBranch == "" {
		t.Fatalf("expected current branch of unborn HEAD to be reported")
	}
}
