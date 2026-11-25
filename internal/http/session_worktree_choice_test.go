package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/storage"
)

func TestCreateSessionWorktreeChoice(t *testing.T) {
	server, projectID, _ := newProjectFileTestServer(t)
	project, err := server.store.GetProject(projectID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	project.Settings[projectWorktreesEnabledSettingKey] = "true"
	if err := server.store.SaveProject(project); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}
	owner, _ := server.sessionManager.Create("build")
	owner.ProjectID = &projectID
	if err := server.sessionManager.Save(owner); err != nil {
		t.Fatalf("failed to save owner: %v", err)
	}
	if err := server.store.CreateSessionWorktree(&storage.SessionWorktree{
		SessionID: owner.ID, ProjectID: projectID, Path: "/tmp/wt-owner", Branch: "DEV-1", BaseRef: "master", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("failed to store worktree: %v", err)
	}

	create := func(worktree string) (*httptest.ResponseRecorder, CreateSessionResponse) {
		body, _ := json.Marshal(CreateSessionRequest{AgentID: "build", ProjectID: projectID, Worktree: worktree, Queued: true})
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
		var resp CreateSessionResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return rec, resp
	}

	_, mainResp := create(sessionWorktreeMain)
	mainSess, err := server.sessionManager.Get(mainResp.ID)
	if err != nil {
		t.Fatalf("main session not created: %v", err)
	}
	if server.sessionNeedsOwnWorktree(mainSess) || server.sessionWorktree(mainSess) != nil {
		t.Fatalf("main folder session must not get a worktree")
	}

	_, joinedResp := create(owner.ID)
	joined, err := server.sessionManager.Get(joinedResp.ID)
	if err != nil {
		t.Fatalf("joined session not created: %v", err)
	}
	if wt := server.sessionWorktree(joined); wt == nil || wt.Path != "/tmp/wt-owner" {
		t.Fatalf("joined session should work in the owner's worktree, got %+v", wt)
	}
	if server.sessionNeedsOwnWorktree(joined) {
		t.Fatalf("joined session must not create its own worktree")
	}
	if err := server.teardownSessionWorktree(joined.ID, completeModeDiscard); err != nil {
		t.Fatalf("teardown of joined session failed: %v", err)
	}
	if wt, _ := server.store.GetSessionWorktree(owner.ID); wt == nil {
		t.Fatalf("completing a joined session must keep the owner's worktree")
	}

	if err := server.store.DeleteSessionWorktree(owner.ID); err != nil {
		t.Fatalf("failed to delete owner worktree: %v", err)
	}
	if joins, _ := server.store.ListSessionWorktreeJoins(); len(joins) != 0 {
		t.Fatalf("removing the owner's worktree must drop joins, got %v", joins)
	}

	if rec, _ := create("missing-session"); rec.Code != http.StatusBadRequest {
		t.Fatalf("joining a session without worktree should fail, got %d", rec.Code)
	}
}
