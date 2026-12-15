package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProjectGitProgressShowsHookOutputWhileCommitRuns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}
	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)

	release := filepath.Join(t.TempDir(), "release")
	hook := "#!/bin/sh\necho running checks\ni=0\nwhile [ ! -f '" + release + "' ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done\n"
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGitTestFile(t, repoDir, "note.txt", "note\n")
	runGitForMindTest(t, repoDir, "add", "--", "note.txt")

	query := "?projectID=" + url.QueryEscape(projectID)
	type progress struct {
		Active bool     `json:"active"`
		Lines  []string `json:"lines"`
	}
	read := func() progress {
		t.Helper()
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/git/progress"+query, nil))
		var p progress
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("status %d: %v", rec.Code, err)
		}
		return p
	}

	commit := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.router.ServeHTTP(commit, httptest.NewRequest(http.MethodPost, "/projects/git/commit"+query, strings.NewReader(`{"message":"add note"}`)))
	}()

	deadline := time.Now().Add(5 * time.Second)
	live := read()
	for !slices.Contains(live.Lines, "running checks") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		live = read()
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	<-done

	if !live.Active || !slices.Equal(live.Lines, []string{"$ git commit", "running checks"}) {
		t.Fatalf("expected live hook output, got %+v", live)
	}
	if commit.Code != http.StatusOK {
		t.Fatalf("commit failed: %d %s", commit.Code, commit.Body.String())
	}
	if read().Active {
		t.Fatal("expected progress to finish with the commit")
	}
}
