package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProjectGitLocalBranchesListAndDelete(t *testing.T) {
	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)
	commitOn := func(branch string) {
		t.Helper()
		runGitForMindTest(t, repoDir, "checkout", "-B", branch)
		runGitForMindTest(t, repoDir, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "work on "+branch)
		runGitForMindTest(t, repoDir, "checkout", "master")
	}
	runGitForMindTest(t, repoDir, "branch", "merged")
	runGitForMindTest(t, repoDir, "tag", "merged")
	commitOn("feature/unmerged")
	commitOn("moved")
	commitOn("gone")
	runGitForMindTest(t, repoDir, "config", "branch.gone.remote", "origin")
	runGitForMindTest(t, repoDir, "config", "branch.gone.merge", "refs/heads/gone")
	runGitForMindTest(t, repoDir, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	runGitForMindTest(t, repoDir, "worktree", "add", "-b", "busy", filepath.Join(t.TempDir(), "busy"))
	runGitForMindTest(t, repoDir, "checkout", "-b", "current")

	query := "?projectID=" + url.QueryEscape(projectID)
	list := func() map[string]ProjectGitLocalBranch {
		t.Helper()
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/git/branches"+query, nil))
		var response ProjectGitLocalBranchesResponse
		if err := json.NewDecoder(rec.Body).Decode(&response); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("list failed: code=%d err=%v", rec.Code, err)
		}
		if response.BaseBranch != "master" {
			t.Fatalf("expected master base, got %q", response.BaseBranch)
		}
		byName := map[string]ProjectGitLocalBranch{}
		for _, branch := range response.Branches {
			byName[branch.Name] = branch
		}
		return byName
	}

	before := list()
	if !before["merged"].Merged || before["feature/unmerged"].Merged {
		t.Fatalf("unexpected merged flags: %#v", before)
	}
	if !before["master"].Base || !before["current"].Current || before["busy"].WorktreePath == "" || !before["gone"].UpstreamGone {
		t.Fatalf("unexpected branch states: %#v", before)
	}
	if got := before["feature/unmerged"]; got.Subject != "work on feature/unmerged" || got.Author != "Test User" || got.UpdatedAt == "" {
		t.Fatalf("unexpected commit details: %#v", got)
	}

	runGitForMindTest(t, repoDir, "branch", "-f", "moved", "gone")
	request := ProjectGitDeleteBranchesRequest{}
	for _, name := range []string{"merged", "feature/unmerged", "master", "current", "busy", "moved", "missing"} {
		request.Branches = append(request.Branches, ProjectGitBranchDeletion{Name: name, Head: before[name].Head})
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/projects/git/branches/delete"+query, strings.NewReader(string(body))))
	var response ProjectGitDeleteBranchesResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("delete failed: code=%d err=%v", rec.Code, err)
	}
	if !slices.Equal(response.Deleted, []string{"merged", "feature/unmerged"}) || len(response.Failed) != 5 {
		t.Fatalf("unexpected deletion result: %#v", response)
	}
	after := list()
	for _, name := range []string{"master", "current", "busy", "moved", "gone"} {
		if _, ok := after[name]; !ok {
			t.Fatalf("expected %s to be kept, got %#v", name, after)
		}
	}
	if len(after) != 5 {
		t.Fatalf("expected only five branches left, got %#v", after)
	}
}

func TestProjectGitLocalBranchesProtectsEveryTrunk(t *testing.T) {
	_, _, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)
	runGitForMindTest(t, repoDir, "checkout", "-b", "main")
	runGitForMindTest(t, repoDir, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "main only")
	runGitForMindTest(t, repoDir, "branch", "merged-into-main")
	runGitForMindTest(t, repoDir, "checkout", "-b", "develop")

	check := func(wantBase string, protected ...string) {
		t.Helper()
		base, branches, err := listProjectGitLocalBranches(repoDir)
		if err != nil || base != wantBase {
			t.Fatalf("expected base %q, got %q err=%v", wantBase, base, err)
		}
		for _, branch := range branches {
			if branch.Base != slices.Contains(protected, branch.Name) || !branch.Merged {
				t.Fatalf("unexpected state for %#v", branch)
			}
		}
	}
	check("master, main", "master", "main")

	runGitForMindTest(t, repoDir, "update-ref", "refs/remotes/origin/develop", "develop")
	runGitForMindTest(t, repoDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
	check("develop", "develop", "master", "main")
}
