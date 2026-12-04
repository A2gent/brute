package http

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/A2gent/brute/internal/tools"
)

const sessionWorktreeCreateToolName = "session_worktree_create"

var sessionWorktreeCreateLocks = struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}{locks: make(map[string]*sync.Mutex)}

func lockSessionWorktreeCreate(sessionID string) func() {
	sessionWorktreeCreateLocks.mu.Lock()
	lock := sessionWorktreeCreateLocks.locks[sessionID]
	if lock == nil {
		lock = &sync.Mutex{}
		sessionWorktreeCreateLocks.locks[sessionID] = lock
	}
	sessionWorktreeCreateLocks.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// sessionWorktreeCreateTool lets an on-demand worktree session create its worktree and moves
// the run's tools (manager) into it; later runs resolve the worktree on their own.
type sessionWorktreeCreateTool struct {
	server    *Server
	sessionID string
	manager   *tools.Manager
}

func (t *sessionWorktreeCreateTool) Name() string { return sessionWorktreeCreateToolName }

func (t *sessionWorktreeCreateTool) Description() string {
	return "Create this session's own git worktree and switch the session's working folder to it. Call it once before adding, changing or deleting any file or running a command that modifies code or git state. Returns the worktree path; calling it again returns the existing worktree."
}

func (t *sessionWorktreeCreateTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"branch":   map[string]interface{}{"type": "string", "description": "Optional branch name. Defaults to the branch chosen when the session was created, then a2gent/<session-short-id>."},
			"base_ref": map[string]interface{}{"type": "string", "description": "Optional base ref for a new branch. Defaults to the base chosen when the session was created, then the project setting."},
		},
	}
}

func (t *sessionWorktreeCreateTool) Execute(_ context.Context, args json.RawMessage) (*tools.Result, error) {
	var params struct {
		Branch  string `json:"branch"`
		BaseRef string `json:"base_ref"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &params); err != nil {
			return nil, fmt.Errorf("invalid parameters: %w", err)
		}
	}
	s := t.server
	sess, err := s.sessionManager.Get(t.sessionID)
	if err != nil {
		return nil, err
	}
	if sess.ProjectID == nil {
		return &tools.Result{Success: false, Error: "session has no project"}, nil
	}

	unlock := lockSessionWorktreeCreate(sess.ID)
	defer unlock()
	wt := s.sessionWorktree(sess)
	if wt == nil {
		branch := strings.TrimSpace(params.Branch)
		if branch == "" {
			branch, _ = sess.Metadata["worktree_branch"].(string)
		}
		baseRef := strings.TrimSpace(params.BaseRef)
		if baseRef == "" {
			baseRef, _ = sess.Metadata["worktree_base_ref"].(string)
		}
		if err := s.createSessionWorktree(sess.ID, *sess.ProjectID, strings.TrimSpace(branch), strings.TrimSpace(baseRef)); err != nil {
			return &tools.Result{Success: false, Error: "failed to create session worktree: " + err.Error()}, nil
		}
		wt = s.sessionWorktree(sess)
	}
	if wt == nil {
		return &tools.Result{Success: false, Error: "worktrees are not enabled for this project"}, nil
	}

	if t.manager != nil && t.manager.WorkDir() != wt.Path {
		t.manager.ReplaceWith(s.toolManagerForSession(sess))
		t.manager.Register(t)
	}
	return &tools.Result{
		Success: true,
		Output: fmt.Sprintf("Session worktree is ready at %s on branch %s. Work only inside this folder from now on: use absolute paths under it and run shell commands from it (cd %s). Do not edit the project root folder.",
			wt.Path, worktreeBranch(wt), wt.Path),
	}, nil
}
