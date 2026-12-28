package http

import (
	"encoding/json"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const transferTestImage = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

func newQueuedProjectSession(t *testing.T, server *Server, task string, metadata map[string]interface{}) *session.Session {
	t.Helper()
	sess, err := server.sessionManager.CreateQueued("build")
	if err != nil {
		t.Fatal(err)
	}
	projectID := remoteTestProjectID
	sess.ProjectID = &projectID
	sess.Metadata = metadata
	sess.AddUserMessageWithImages(task, []session.ImageAttachment{{Name: "p.png", MediaType: "image/png", DataBase64: transferTestImage}})
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func serialMetadata(paused bool) map[string]interface{} {
	return map[string]interface{}{sessionQueueModeMetadataKey: sessionQueueModeSerial, sessionQueueAutoStartKey: true, sessionQueuePausedKey: paused}
}

func transfer(t *testing.T, server *Server, ids ...string) transferSessionsResponse {
	t.Helper()
	var out transferSessionsResponse
	if code := callJSON(t, server, stdhttp.MethodPost, "/projects/"+remoteTestProjectID+"/sessions/transfer", transferSessionsRequest{DeviceID: "r", SessionIDs: ids}, &out); code != stdhttp.StatusOK {
		t.Fatalf("transfer status = %d", code)
	}
	return out
}

func TestTransferProjectSessionsKeepsQueueState(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	pausedMeta := serialMetadata(true)
	pausedMeta["provider"], pausedMeta["model"] = "openai", "test-model"
	pausedMeta["reasoning_effort"], pausedMeta[sessionTaskEffortMetadataKey] = "high", "high"
	pausedMeta[sessionWorktreeModeKey], pausedMeta["worktree_branch"], pausedMeta["worktree_base_ref"] = sessionWorktreeNew, "feature", "main"
	paused := newQueuedProjectSession(t, server, "paused in /a/repo", pausedMeta)
	manual := newQueuedProjectSession(t, server, "manual", nil)
	auto := newQueuedProjectSession(t, server, "auto", serialMetadata(false))

	out := transfer(t, server, paused.ID, manual.ID, auto.ID, paused.ID)
	if len(out.Moved) != 3 || len(out.Skipped) != 0 {
		t.Fatalf("result = %+v", out)
	}
	for _, moved := range out.Moved {
		local, err := server.sessionManager.Get(moved.SessionID)
		if err != nil || local.Status != session.StatusDismissed || sessionArchivedAt(local) == nil ||
			local.Metadata["moved_to_session_id"] != moved.RemoteSessionID || local.Metadata["moved_to_device_id"] != "r" || local.Metadata["moved_to_device_name"] != "Name r" {
			t.Fatalf("local = %+v, %v", local, err)
		}
	}
	got, err := remote.sessionManager.Get(out.Moved[0].RemoteSessionID)
	if err != nil || got.Status != session.StatusQueued || !sessionIsQueuePaused(got) || !sessionIsSerialQueuedAutoRun(got) || got.Messages[0].Content != "paused in /remote/repo" || len(got.Messages[0].Images) != 1 {
		t.Fatalf("remote paused = %+v, %v", got, err)
	}
	for key, want := range map[string]string{"provider": "openai", "model": "test-model", "reasoning_effort": "high", sessionTaskEffortMetadataKey: "high", sessionWorktreeModeKey: "new", "worktree_branch": "feature", "worktree_base_ref": "main"} {
		if got.Metadata[key] != want {
			t.Errorf("remote %s = %v, want %s", key, got.Metadata[key], want)
		}
	}
	if got, err = remote.sessionManager.Get(out.Moved[1].RemoteSessionID); err != nil || got.Status != session.StatusQueued || sessionIsSerialQueuedAutoRun(got) {
		t.Fatalf("remote manual = %+v, %v", got, err)
	}
	remote.waitForRun(t, out.Moved[2].RemoteSessionID)
}

func TestTransferProjectSessionsSkipsIneligible(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	archived := newQueuedProjectSession(t, server, "archived", nil)
	now := time.Now()
	archived.Metadata = storage.SetSessionMetadataTime(archived.Metadata, storage.SessionArchivedAtKey, &now)
	foreign := newQueuedProjectSession(t, server, "foreign", nil)
	foreign.ProjectID = nil
	docker := newQueuedProjectSession(t, server, "docker", map[string]interface{}{"docker_agent_id": "d"})
	command := newQueuedProjectSession(t, server, "/now go", nil)
	for _, sess := range []*session.Session{archived, foreign} {
		if err := server.sessionManager.Save(sess); err != nil {
			t.Fatal(err)
		}
	}
	busy := newQueuedProjectSession(t, server, "busy", nil)
	_, release, err := server.sessionManager.AcquireRun(t.Context(), busy.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	out := transfer(t, server, archived.ID, foreign.ID, docker.ID, command.ID, busy.ID, "missing")
	for id, want := range map[string]string{archived.ID: "is archived", foreign.ID: "another project", docker.ID: "Docker", command.ID: "queue command", busy.ID: "busy", "missing": "not found"} {
		if reason := skippedReason(out, id); !strings.Contains(reason, want) {
			t.Errorf("reason = %q, want %q", reason, want)
		}
	}
	if left, err := remote.sessionManager.List(); err != nil || len(out.Moved) != 0 || len(left) != 0 {
		t.Fatalf("moved = %+v remote = %d, %v", out.Moved, len(left), err)
	}
}

func TestTransferProjectSessionsRemoteFailureKeepsLocal(t *testing.T) {
	for name, tc := range map[string]struct {
		create func(stdhttp.ResponseWriter)
		reason string
		tries  int32
	}{
		"rejected": {func(w stdhttp.ResponseWriter) {
			w.WriteHeader(stdhttp.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"Unified agent not found"}`)
		}, "Unified agent not found", 2},
		"no response": {func(stdhttp.ResponseWriter) { panic(stdhttp.ErrAbortHandler) }, "may exist on the device", 1},
	} {
		t.Run(name, func(t *testing.T) {
			var tries atomic.Int32
			remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
				if r.URL.Path == "/projects" {
					_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
					return
				}
				tries.Add(1)
				tc.create(w)
			}))
			defer remote.Close()
			server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
			first := newQueuedProjectSession(t, server, "one", serialMetadata(true))
			second := newQueuedProjectSession(t, server, "two", serialMetadata(true))
			out := transfer(t, server, first.ID, second.ID)
			if len(out.Skipped) != 2 || !strings.Contains(skippedReason(out, first.ID), tc.reason) || tries.Load() != tc.tries {
				t.Fatalf("result = %+v tries = %d", out, tries.Load())
			}
			for _, id := range []string{first.ID, second.ID} {
				local, err := server.sessionManager.Get(id)
				if err != nil || local.Status != session.StatusQueued || sessionArchivedAt(local) != nil || local.Metadata["moved_to_session_id"] != nil {
					t.Fatalf("local = %+v, %v", local, err)
				}
				if _, release, err := server.sessionManager.AcquireRun(t.Context(), id); err != nil {
					t.Fatal("the run lease was not released")
				} else {
					release()
				}
			}
			if len(server.serialQueueClaimed) != 0 {
				t.Fatalf("claims left: %v", server.serialQueueClaimed)
			}
		})
	}
}

func TestTransferProjectSessionsReportsMissingAgent(t *testing.T) {
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path == "/projects" {
			_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
			return
		}
		w.WriteHeader(stdhttp.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"Unified agent not found: dev-coder"}`)
	}))
	defer remote.Close()
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	sess := newQueuedProjectSession(t, server, "one", map[string]interface{}{"unified_agent_id": "dev-coder"})
	out := transfer(t, server, sess.ID)
	if len(out.Moved) != 0 || len(out.Skipped) != 1 || out.Skipped[0].AgentMissingID != "dev-coder" {
		t.Fatalf("result = %+v", out)
	}
}

func TestTransferProjectSessionsUsesAgentChoice(t *testing.T) {
	var agents []string
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path == "/projects" {
			_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
			return
		}
		var req CreateSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		agents = append(agents, req.UnifiedAgentID)
		w.WriteHeader(stdhttp.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"s1","status":"queued"}`)
	}))
	defer remote.Close()
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	chosen := newQueuedProjectSession(t, server, "chosen", map[string]interface{}{"unified_agent_id": "dev-coder"})
	defaulted := newQueuedProjectSession(t, server, "default", map[string]interface{}{"unified_agent_id": "dev-coder"})
	for _, tc := range []struct {
		id         string
		agentID    string
		useDefault bool
	}{{chosen.ID, "other-agent", false}, {defaulted.ID, "", true}} {
		var out transferSessionsResponse
		if code := callJSON(t, server, stdhttp.MethodPost, "/projects/"+remoteTestProjectID+"/sessions/transfer", transferSessionsRequest{DeviceID: "r", SessionIDs: []string{tc.id}, UnifiedAgentID: tc.agentID, UseDeviceDefault: tc.useDefault}, &out); code != stdhttp.StatusOK || len(out.Moved) != 1 {
			t.Fatalf("code = %d, result = %+v", code, out)
		}
	}
	if strings.Join(agents, ",") != "other-agent," {
		t.Fatalf("remote agents = %v", agents)
	}
}

func TestTransferProjectSessionsHidesSessionFromLocalQueue(t *testing.T) {
	entered, finish := make(chan struct{}), make(chan struct{})
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path == "/projects" {
			_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
			return
		}
		close(entered)
		<-finish
		w.WriteHeader(stdhttp.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"s1","status":"queued"}`)
	}))
	defer remote.Close()
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	sess := newQueuedProjectSession(t, server, "one", serialMetadata(false))
	done := make(chan transferSessionsResponse, 1)
	go func() { done <- transfer(t, server, sess.ID) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the remote create was not called")
	}
	scope := serialQueueScopeForSession(sess)
	if next, err := server.nextSerialQueuedSession(scope); err != nil || next != nil {
		t.Errorf("queue picked %+v, %v", next, err)
	}
	if server.hasUnclaimedSerialQueuedSession(scope) {
		t.Error("the queue would keep respawning workers")
	}
	if _, code, _ := server.startQueuedSession(sess.ID); code != stdhttp.StatusConflict {
		t.Errorf("manual start code = %d", code)
	}
	close(finish)
	if out := <-done; len(out.Moved) != 1 {
		t.Fatalf("result = %+v", out)
	}
}

func TestTransferProjectSessionsSkipsSlotWaiter(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	sess := newQueuedProjectSession(t, server, "from telegram", nil)
	_, waiter := server.registerSlotWaiter(t.Context(), sess.ID)
	defer server.unregisterSlotWaiter(sess.ID, waiter)
	if out := transfer(t, server, sess.ID); len(out.Moved) != 0 || skippedReason(out, sess.ID) != "the session is starting" {
		t.Fatalf("result = %+v", out)
	}
}

func TestMovedSessionCannotBeRestored(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	metadata := serialMetadata(true)
	metadata[sessionNeedsFeedbackKey] = true
	sess := newQueuedProjectSession(t, server, "one", metadata)
	out := transfer(t, server, sess.ID)
	if len(out.Moved) != 1 {
		t.Fatalf("result = %+v", out)
	}
	if got, err := remote.sessionManager.Get(out.Moved[0].RemoteSessionID); err != nil || !sessionNeedsFeedback(got) {
		t.Fatalf("remote = %+v, %v", got, err)
	}
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodPost, "/sessions/"+sess.ID+"/unarchive", nil))
	if rec.Code != stdhttp.StatusConflict {
		t.Fatalf("unarchive status = %d", rec.Code)
	}
	if local, err := server.sessionManager.Get(sess.ID); err != nil || local.Status != session.StatusDismissed {
		t.Fatalf("local = %+v, %v", local, err)
	}
}

func TestQueuePauseSkipsLeasedSession(t *testing.T) {
	server := newRemoteSessionsLocalServer(t, nil)
	sess := newQueuedProjectSession(t, server, "one", serialMetadata(false))
	_, release, err := server.sessionManager.AcquireRun(t.Context(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var out QueueSessionsMutationResponse
	callJSON(t, server, stdhttp.MethodPost, "/sessions/queue/pause", QueueSessionsRequest{SessionIDs: []string{sess.ID}}, &out)
	if len(out.Skipped) != 1 {
		t.Fatalf("result = %+v", out)
	}
}
