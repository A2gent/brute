package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
	"github.com/go-chi/chi/v5"
)

func newSessionArchiveTestServer(t *testing.T) (*Server, *session.Manager) {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()

	sessionManager := session.NewManager(store)
	return NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), sessionManager, store, speechcache.New(0), 0), sessionManager
}

func callSessionArchiveHandler(t *testing.T, handler http.HandlerFunc, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+sessionID+"/archive", nil)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("sessionID", sessionID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func listSessionIDs(t *testing.T, server *Server, query string) map[string]SessionListItem {
	t.Helper()
	rec := httptest.NewRecorder()
	server.handleListSessions(rec, httptest.NewRequest(http.MethodGet, "/sessions"+query, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var items []SessionListItem
	if err := json.NewDecoder(rec.Body).Decode(&items); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	out := make(map[string]SessionListItem, len(items))
	for _, item := range items {
		out[item.ID] = item
	}
	return out
}

func TestArchiveSessionHidesItAndDescendantsFromDefaultList(t *testing.T) {
	server, sessionManager := newSessionArchiveTestServer(t)

	parent, err := sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	parent.SetStatus(session.StatusCompleted)
	if err := sessionManager.Save(parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	child, err := sessionManager.CreateWithParent("build", parent.ID)
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	child.SetStatus(session.StatusCompleted)
	if err := sessionManager.Save(child); err != nil {
		t.Fatalf("save child: %v", err)
	}
	other, err := sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create other: %v", err)
	}

	rec := callSessionArchiveHandler(t, server.handleArchiveSession, parent.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp SessionResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode archive response: %v", err)
	}
	if resp.ArchivedAt == nil {
		t.Fatalf("expected archived_at on response")
	}

	active := listSessionIDs(t, server, "")
	if _, ok := active[parent.ID]; ok {
		t.Fatalf("archived parent must be hidden from default list")
	}
	if _, ok := active[child.ID]; ok {
		t.Fatalf("archived child must be hidden from default list")
	}
	if _, ok := active[other.ID]; !ok {
		t.Fatalf("non-archived session must stay in default list")
	}

	archived := listSessionIDs(t, server, "?archived=only")
	if len(archived) != 2 || archived[parent.ID].ArchivedAt == nil {
		t.Fatalf("archived=only should return parent and child with archived_at, got %#v", archived)
	}
	if all := listSessionIDs(t, server, "?archived=include"); len(all) != 3 {
		t.Fatalf("archived=include should return all sessions, got %d", len(all))
	}

	// Restoring clears the analysis marker so new work in the session gets reviewed again.
	reloaded, err := sessionManager.Get(parent.ID)
	if err != nil {
		t.Fatalf("reload parent: %v", err)
	}
	reloaded.Metadata[storage.SessionArchiveAnalyzedAtKey] = "2026-01-01T00:00:00Z"
	if err := sessionManager.Save(reloaded); err != nil {
		t.Fatalf("save analyzed marker: %v", err)
	}
	if rec := callSessionArchiveHandler(t, server.handleUnarchiveSession, parent.ID); rec.Code != http.StatusOK {
		t.Fatalf("unarchive status = %d, body = %s", rec.Code, rec.Body.String())
	}
	restored, err := sessionManager.Get(parent.ID)
	if err != nil {
		t.Fatalf("reload restored: %v", err)
	}
	if _, ok := restored.Metadata[storage.SessionArchivedAtKey]; ok {
		t.Fatalf("expected archived_at cleared")
	}
	if _, ok := restored.Metadata[storage.SessionArchiveAnalyzedAtKey]; ok {
		t.Fatalf("expected archive_analyzed_at cleared")
	}
	if _, ok := listSessionIDs(t, server, "")[child.ID]; !ok {
		t.Fatalf("restoring parent should restore descendants too")
	}
}

func TestArchiveSessionRejectsRunningSession(t *testing.T) {
	server, sessionManager := newSessionArchiveTestServer(t)
	sess, err := sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// WHY: a running agent loop saves its in-memory metadata and would silently drop archived_at.
	rec := callSessionArchiveHandler(t, server.handleArchiveSession, sess.ID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
}

func TestCreateChildAllowedUnderArchivedParent(t *testing.T) {
	server, sessionManager := newSessionArchiveTestServer(t)
	parent, err := sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	parent.SetStatus(session.StatusCompleted)
	if err := sessionManager.Save(parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	if rec := callSessionArchiveHandler(t, server.handleArchiveSession, parent.ID); rec.Code != http.StatusOK {
		t.Fatalf("archive status = %d, body = %s", rec.Code, rec.Body.String())
	}

	body, err := json.Marshal(CreateSessionRequest{AgentID: "build", ParentID: parent.ID, Task: "child"})
	if err != nil {
		t.Fatalf("marshal child request: %v", err)
	}
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(string(body))))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create child status = %d, want created: %s", rec.Code, rec.Body.String())
	}
}

// buildParentChainWithRunningGrandchild creates completed parent -> completed child -> running grandchild.
func buildParentChainWithRunningGrandchild(t *testing.T, sm *session.Manager) (parent, child, grandchild *session.Session) {
	t.Helper()
	parent, _ = sm.Create("build")
	parent.SetStatus(session.StatusCompleted)
	child, _ = sm.CreateWithParent("build", parent.ID)
	child.SetStatus(session.StatusCompleted)
	grandchild, _ = sm.CreateWithParent("build", child.ID)
	grandchild.SetStatus(session.StatusRunning)
	for _, s := range []*session.Session{parent, child, grandchild} {
		if err := sm.Save(s); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	return parent, child, grandchild
}

func TestArchiveSessionKeepsRunningDeepDescendantVisible(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)
	parent, child, grandchild := buildParentChainWithRunningGrandchild(t, sm)

	if rec := callSessionArchiveHandler(t, server.handleArchiveSession, parent.ID); rec.Code != http.StatusOK {
		t.Fatalf("archive status = %d, body = %s", rec.Code, rec.Body.String())
	}
	active := listSessionIDs(t, server, "")
	if _, ok := active[grandchild.ID]; !ok {
		t.Fatalf("running grandchild must stay in default list")
	}
	if _, ok := active[parent.ID]; ok {
		t.Fatalf("archived parent must be hidden")
	}
	if _, ok := active[child.ID]; ok {
		t.Fatalf("archived idle child must be hidden")
	}
}

func TestDeleteSessionKeepsRunningDeepDescendant(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)
	parent, child, grandchild := buildParentChainWithRunningGrandchild(t, sm)
	for _, id := range []string{parent.ID, child.ID, grandchild.ID} {
		server.beginSessionSummary(id)
	}

	rec := callSessionArchiveHandler(t, server.handleDeleteSession, parent.ID)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, body = %s", rec.Code, rec.Body.String())
	}
	active := listSessionIDs(t, server, "")
	if _, ok := active[grandchild.ID]; !ok {
		t.Fatalf("running grandchild must survive deleting its ancestors")
	}
	if active[grandchild.ID].ParentID != "" {
		t.Fatalf("surviving grandchild should be detached, got parent %q", active[grandchild.ID].ParentID)
	}
	if _, ok := active[parent.ID]; ok {
		t.Fatalf("deleted parent must be gone")
	}
	if _, err := sm.Get(child.ID); err == nil {
		t.Fatalf("idle child should be deleted")
	}
	// Process-local summary state must not outlive deleted sessions.
	for _, id := range []string{parent.ID, child.ID} {
		if _, ok := server.sessionSummaryHistory[id]; ok {
			t.Fatalf("summary history kept for deleted session %s", id)
		}
		if _, ok := server.sessionSummaryLatest[id]; ok {
			t.Fatalf("summary token kept for deleted session %s", id)
		}
	}
	if _, ok := server.sessionSummaryHistory[grandchild.ID]; !ok {
		t.Fatalf("surviving grandchild lost its summary history")
	}
}

func TestArchiveSessionDetachesQueuedFollowUps(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)
	parent, err := sm.Create("build")
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	parent.SetStatus(session.StatusCompleted)
	if err := sm.Save(parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	done, err := sm.CreateWithParent("build", parent.ID)
	if err != nil {
		t.Fatalf("create done child: %v", err)
	}
	done.SetStatus(session.StatusCompleted)
	if err := sm.Save(done); err != nil {
		t.Fatalf("save done child: %v", err)
	}
	queued, err := sm.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued child: %v", err)
	}
	queued.ParentID = &parent.ID
	queued.AddUserMessage("follow-up")
	if err := sm.Save(queued); err != nil {
		t.Fatalf("save queued child: %v", err)
	}

	previewRec := callSessionArchiveHandler(t, server.handleCompletePreview, parent.ID)
	var preview completePreviewResponse
	if err := json.NewDecoder(previewRec.Body).Decode(&preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if preview.QueuedFollowUps != 1 {
		t.Fatalf("preview queued_follow_ups = %d, want 1", preview.QueuedFollowUps)
	}

	if rec := callSessionArchiveHandler(t, server.handleArchiveSession, parent.ID); rec.Code != http.StatusOK {
		t.Fatalf("archive status = %d, body = %s", rec.Code, rec.Body.String())
	}
	active := listSessionIDs(t, server, "")
	item, ok := active[queued.ID]
	if !ok {
		t.Fatalf("queued follow-up must stay in default list")
	}
	if item.ParentID != "" || item.ArchivedAt != nil {
		t.Fatalf("queued follow-up should be an active root, got parent %q archived %v", item.ParentID, item.ArchivedAt)
	}
	if _, ok := active[done.ID]; ok {
		t.Fatalf("finished child must be archived with its parent")
	}
	if stuck := listSessionIDs(t, server, "?archived=queued"); len(stuck) != 0 {
		t.Fatalf("no archived queued sessions expected, got %#v", stuck)
	}

	now := time.Now()
	queued.Metadata = storage.SetSessionMetadataTime(queued.Metadata, storage.SessionArchivedAtKey, &now)
	if err := sm.Save(queued); err != nil {
		t.Fatalf("archive queued directly: %v", err)
	}
	stuck := listSessionIDs(t, server, "?archived=queued")
	if _, ok := stuck[queued.ID]; !ok || len(stuck) != 1 {
		t.Fatalf("archived=queued should list only the dormant queued session, got %#v", stuck)
	}
}

func TestUnarchiveQueuedChildOfArchivedParentDetachesIt(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)
	now := time.Now()
	parent, err := sm.Create("build")
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	parent.SetStatus(session.StatusCompleted)
	parent.Metadata = storage.SetSessionMetadataTime(parent.Metadata, storage.SessionArchivedAtKey, &now)
	if err := sm.Save(parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	child, err := sm.CreateQueued("build")
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	child.ParentID = &parent.ID
	child.Metadata = storage.SetSessionMetadataTime(child.Metadata, storage.SessionArchivedAtKey, &now)
	if err := sm.Save(child); err != nil {
		t.Fatalf("save child: %v", err)
	}

	if rec := callSessionArchiveHandler(t, server.handleUnarchiveSession, child.ID); rec.Code != http.StatusOK {
		t.Fatalf("unarchive status = %d, body = %s", rec.Code, rec.Body.String())
	}
	item, ok := listSessionIDs(t, server, "")[child.ID]
	if !ok || item.ParentID != "" {
		t.Fatalf("restored queued child should be a visible root, got %#v (found %v)", item, ok)
	}
}
