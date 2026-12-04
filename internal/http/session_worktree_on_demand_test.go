package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
)

type onDemandStubTool struct{ name string }

func (t onDemandStubTool) Name() string        { return t.name }
func (t onDemandStubTool) Description() string { return t.name }
func (t onDemandStubTool) Schema() map[string]interface{} {
	return map[string]interface{}{"type": "object"}
}
func (t onDemandStubTool) Execute(context.Context, json.RawMessage) (*tools.Result, error) {
	return &tools.Result{Success: true, Output: t.name + "-ok"}, nil
}

func newOnDemandWorktreeTestServer(t *testing.T) (*Server, string, string, func(worktree string, branch string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}
	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)
	worktreesDir := t.TempDir()
	project, err := server.store.GetProject(projectID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	project.Settings[projectWorktreesEnabledSettingKey] = "true"
	project.Settings[projectWorktreesDirectorySettingKey] = worktreesDir
	project.Settings[projectWorktreesBaseRefSettingKey] = "master"
	if err := server.store.SaveProject(project); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	create := func(worktree string, branch string) string {
		body, _ := json.Marshal(CreateSessionRequest{AgentID: "build", ProjectID: projectID, Worktree: worktree, Branch: branch})
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create session: status %d body %s", rec.Code, rec.Body.String())
		}
		var resp CreateSessionResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp.ID
	}
	return server, repoDir, worktreesDir, create
}

func TestSessionWorktreeOnDemandCreatedByAgentTool(t *testing.T) {
	server, repoDir, worktreesDir, create := newOnDemandWorktreeTestServer(t)

	mainSess, _ := server.sessionManager.Get(create(sessionWorktreeMain, ""))
	if _, ok := server.toolManagerForSession(mainSess).Get(sessionWorktreeCreateToolName); ok {
		t.Fatalf("main folder session must not get %s", sessionWorktreeCreateToolName)
	}

	id := create(sessionWorktreeNew, "feature/lazy")
	sess, err := server.sessionManager.Get(id)
	if err != nil {
		t.Fatalf("failed to load session: %v", err)
	}
	if wt, _ := server.store.GetSessionWorktree(id); wt != nil {
		t.Fatalf("worktree must not be created at session creation, got %+v", wt)
	}
	if server.sessionNeedsOwnWorktree(sess) {
		t.Fatalf("on-demand session must not be provisioned by start or queue paths")
	}
	if got := server.resolveSessionWorkDir(sess); got != repoDir {
		t.Fatalf("workdir before the tool = %q, want main folder %q", got, repoDir)
	}
	if section, _ := server.resolveEnvironmentContextSection(sess); !strings.Contains(section, "call the `session_worktree_create` tool once") {
		t.Fatalf("environment section misses the on-demand worktree rule: %s", section)
	}

	manager := server.toolManagerForSession(sess)
	if manager == server.toolManager {
		t.Fatalf("on-demand session must not share the server tool manager")
	}
	manager.Register(onDemandStubTool{name: "request_write"})
	result, err := manager.Execute(context.Background(), sessionWorktreeCreateToolName, json.RawMessage(`{}`))
	if err != nil || !result.Success {
		t.Fatalf("tool failed: result=%+v err=%v", result, err)
	}
	wtPath := filepath.Join(worktreesDir, "a2gent-"+id[:8])
	if !strings.Contains(result.Output, wtPath) {
		t.Fatalf("tool output should name the worktree path %q: %s", wtPath, result.Output)
	}
	if branch, _ := currentGitBranch(wtPath); branch != "feature/lazy" {
		t.Fatalf("worktree branch = %q, want the composer branch feature/lazy", branch)
	}
	if manager.WorkDir() != wtPath {
		t.Fatalf("run manager workdir = %q, want worktree %q", manager.WorkDir(), wtPath)
	}
	if got := server.resolveSessionWorkDir(sess); got != wtPath {
		t.Fatalf("session workdir = %q, want worktree %q", got, wtPath)
	}
	for _, name := range []string{"request_write", "man", "parallel", "pipeline", sessionWorktreeCreateToolName} {
		if _, ok := manager.Get(name); !ok {
			t.Fatalf("tool %s must survive the worktree switch", name)
		}
	}
	batch, err := manager.Execute(context.Background(), "parallel", json.RawMessage(`{"steps":[{"tool":"request_write","args":{}}]}`))
	if err != nil || !batch.Success || !strings.Contains(batch.Output, "request_write-ok") {
		t.Fatalf("parallel must dispatch to the switched manager: result=%+v err=%v", batch, err)
	}

	again, err := manager.Execute(context.Background(), sessionWorktreeCreateToolName, json.RawMessage(`{}`))
	if err != nil || !again.Success || !strings.Contains(again.Output, wtPath) {
		t.Fatalf("second call should return the existing worktree: result=%+v err=%v", again, err)
	}
}

func TestSessionWorktreeOnDemandConcurrentCreate(t *testing.T) {
	server, _, worktreesDir, create := newOnDemandWorktreeTestServer(t)
	id := create(sessionWorktreeNew, "")
	sess, err := server.sessionManager.Get(id)
	if err != nil {
		t.Fatalf("failed to load session: %v", err)
	}
	manager := server.toolManagerForSession(sess)

	var wg sync.WaitGroup
	results := make([]*tools.Result, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = manager.Execute(context.Background(), sessionWorktreeCreateToolName, json.RawMessage(`{}`))
		}(i)
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || results[i] == nil || !results[i].Success {
			t.Fatalf("call %d failed: result=%+v err=%v", i, results[i], errs[i])
		}
	}
	entries, err := os.ReadDir(worktreesDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected exactly one worktree, got %d entries err=%v", len(entries), err)
	}
	if manager.WorkDir() != filepath.Join(worktreesDir, entries[0].Name()) {
		t.Fatalf("run manager workdir = %q", manager.WorkDir())
	}
}

func TestSessionWorktreeOnDemandHandoffPinsMainFolder(t *testing.T) {
	server, _, _, create := newOnDemandWorktreeTestServer(t)
	id := create(sessionWorktreeNew, "feature/handoff")
	sess, err := server.sessionManager.Get(id)
	if err != nil {
		t.Fatalf("failed to load session: %v", err)
	}
	if result, err := server.toolManagerForSession(sess).Execute(context.Background(), sessionWorktreeCreateToolName, json.RawMessage(`{}`)); err != nil || !result.Success {
		t.Fatalf("tool failed: result=%+v err=%v", result, err)
	}
	if err := server.sessionManager.SetSessionStatus(id, string(session.StatusCompleted)); err != nil {
		t.Fatalf("failed to stop session: %v", err)
	}
	if rec := serveWorktreeTest(server, http.MethodPost, "/sessions/"+id+"/worktree/handoff"); rec.Code != http.StatusOK {
		t.Fatalf("handoff failed: %d %s", rec.Code, rec.Body.String())
	}
	sess, _ = server.sessionManager.Get(id)
	if mode, _ := sess.Metadata[sessionWorktreeModeKey].(string); mode != sessionWorktreeMain {
		t.Fatalf("worktree_mode after handoff = %q, want %q", mode, sessionWorktreeMain)
	}
	if _, ok := sess.Metadata["worktree_branch"]; ok {
		t.Fatalf("worktree_branch must be cleared after handoff")
	}
	if server.sessionWorktreeOnDemand(sess) {
		t.Fatalf("on-demand creation must stay off after handoff")
	}
}
