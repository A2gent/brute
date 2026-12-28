package http

import (
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
)

func postForError(t *testing.T, server *Server, path string, body interface{}) (int, string) {
	t.Helper()
	var out struct {
		Error string `json:"error"`
	}
	code := callJSON(t, server, stdhttp.MethodPost, path, body, &out)
	return code, out.Error
}

func transferWhile(t *testing.T, during func(*Server, *session.Session)) (*Server, *session.Session, transferSessionsResponse, int) {
	t.Helper()
	entered, finish := make(chan struct{}), make(chan struct{})
	deletes := 0
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		switch {
		case r.URL.Path == "/projects":
			_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
		case r.Method == stdhttp.MethodDelete:
			deletes++
			w.WriteHeader(stdhttp.StatusNoContent)
		default:
			close(entered)
			<-finish
			w.WriteHeader(stdhttp.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"s1","status":"completed","message_count":5}`)
		}
	}))
	t.Cleanup(remote.Close)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	sess := newStartedProjectSession(t, server, session.StatusCompleted, nil)
	done := make(chan transferSessionsResponse, 1)
	go func() { done <- transfer(t, server, sess.ID) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(finish)
		t.Fatal("the remote import was not called")
	}
	during(server, sess)
	close(finish)
	return server, sess, <-done, deletes
}

func TestTransferRejectsMessagesDuringMove(t *testing.T) {
	server, sess, out, deletes := transferWhile(t, func(server *Server, sess *session.Session) {
		for _, action := range []string{"/inject", "/queue"} {
			code, reason := postForError(t, server, "/sessions/"+sess.ID+action, ChatRequest{Message: "late"})
			if code != stdhttp.StatusConflict || !strings.Contains(reason, "the session is being moved") {
				t.Errorf("%s = %d %q", action, code, reason)
			}
		}
	})
	if len(out.Moved) != 1 || deletes != 0 {
		t.Fatalf("result = %+v deletes = %d", out, deletes)
	}
	pending, err := server.sessionManager.ListPendingMessages(sess.ID)
	local, getErr := server.sessionManager.Get(sess.ID)
	if err != nil || getErr != nil || len(pending) != 0 || len(local.Messages) != 5 {
		t.Fatalf("pending = %d local = %+v, %v, %v", len(pending), local, err, getErr)
	}
}

func TestTransferDeletesCopyWhenSessionChanged(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *Server, *session.Session){
		"message": func(t *testing.T, server *Server, sess *session.Session) {
			if _, err := server.sessionManager.InjectUserMessage(sess.ID, "late", nil); err != nil {
				t.Error(err)
			}
		},
		"pending message": func(t *testing.T, server *Server, sess *session.Session) {
			if _, err := server.sessionManager.QueuePendingMessage(sess.ID, "late", nil); err != nil {
				t.Error(err)
			}
		},
		"running child": func(t *testing.T, server *Server, sess *session.Session) {
			addChildSession(t, server, sess, session.StatusRunning)
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, sess, out, deletes := transferWhile(t, func(server *Server, sess *session.Session) { change(t, server, sess) })
			if len(out.Moved) != 0 || deletes != 1 || !strings.Contains(skippedReason(out, sess.ID), "copy on the device was deleted") {
				t.Fatalf("result = %+v deletes = %d", out, deletes)
			}
			if local, err := server.sessionManager.Get(sess.ID); err != nil || sessionArchivedAt(local) != nil || sessionMovedToDevice(local) {
				t.Fatalf("local = %+v, %v", local, err)
			}
			if reason, err := server.writeUnlessMoved(sess.ID, func() error { return nil }); reason != "" || err != nil {
				t.Fatalf("the session is still blocked: %q, %v", reason, err)
			}
		})
	}
}

func TestMovedSessionCannotBeContinued(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	sess := newStartedProjectSession(t, server, session.StatusCompleted, nil)
	if out := transfer(t, server, sess.ID); len(out.Moved) != 1 {
		t.Fatalf("result = %+v", out)
	}
	for path, body := range map[string]interface{}{
		"/chat":                 ChatRequest{Message: "more"},
		"/chat/stream":          ChatRequest{Message: "more"},
		"/inject":               ChatRequest{Message: "more"},
		"/queue":                ChatRequest{Message: "more"},
		"/answer":               map[string]string{"answer": "yes"},
		"/provider-transitions": map[string]string{"id": "t1", "provider": "openai"},
	} {
		if code, reason := postForError(t, server, "/sessions/"+sess.ID+path, body); code != stdhttp.StatusConflict || !strings.Contains(reason, "moved to Name r") {
			t.Errorf("%s = %d %q", path, code, reason)
		}
	}
	local, err := server.sessionManager.Get(sess.ID)
	if err != nil || len(local.Messages) != 5 || local.Status != session.StatusCompleted {
		t.Fatalf("local = %+v, %v", local, err)
	}
	if err := pendingDeliveryBlocked(local); err == nil {
		t.Error("a waiting message could be delivered")
	}
}

func importRequest(projectID string, images ...session.ImageAttachment) importSessionRequest {
	return importSessionRequest{
		Session: CreateSessionRequest{ProjectID: projectID},
		History: sessionHistory{Messages: []session.Message{{Role: "user", Content: "hi", Images: images}}},
	}
}

func TestImportSessionKeepsOnlyKnownMetadata(t *testing.T) {
	server := newRemoteSessionsLocalServer(t, nil)
	req := importRequest(remoteTestProjectID)
	req.Session.Metadata = map[string]interface{}{
		"unified_agent_id": "a", "docker_agent_id": "d", "launch_target": "agent", movedToSessionIDKey: "x",
		sessionSkipTelegramSyncKey: true, sessionNeedsFeedbackKey: true, "plan_spec": "p", "reasoning_effort": "high",
	}
	var out importSessionResponse
	if code := callJSON(t, server, stdhttp.MethodPost, "/sessions/import", req, &out); code != stdhttp.StatusCreated {
		t.Fatalf("status = %d", code)
	}
	got, err := server.sessionManager.Get(out.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"unified_agent_id", "docker_agent_id", "launch_target", movedToSessionIDKey} {
		if value, ok := got.Metadata[key]; ok {
			t.Errorf("%s = %v", key, value)
		}
	}
	if got.Metadata[sessionSkipTelegramSyncKey] != true || got.Metadata[sessionNeedsFeedbackKey] != true || got.Metadata["plan_spec"] != "p" || got.Metadata["reasoning_effort"] != "high" {
		t.Errorf("metadata = %v", got.Metadata)
	}
}

func TestImportSessionRejectsInvalidImages(t *testing.T) {
	server := newRemoteSessionsLocalServer(t, nil)
	for name, img := range map[string]session.ImageAttachment{
		"not base64":   {DataBase64: "%%%"},
		"not an image": {DataBase64: "aGVsbG8="},
		"bad data url": {URL: "data:image/png;base64,aGVsbG8="},
	} {
		if code, reason := postForError(t, server, "/sessions/import", importRequest(remoteTestProjectID, img)); code != stdhttp.StatusBadRequest || !strings.Contains(reason, "message 1") {
			t.Errorf("%s = %d %q", name, code, reason)
		}
	}
	if left, err := server.sessionManager.List(); err != nil || len(left) != 0 {
		t.Fatalf("sessions = %d, %v", len(left), err)
	}
}

func TestImportSessionWorktreeRollback(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}
	server, projectID, repoDir := newProjectFileTestServer(t)
	initMindGitTestRepo(t, repoDir)
	project, err := server.store.GetProject(projectID)
	if err != nil {
		t.Fatal(err)
	}
	project.Settings[projectWorktreesEnabledSettingKey] = "true"
	project.Settings[projectWorktreesDirectorySettingKey] = t.TempDir()
	project.Settings[projectWorktreesBaseRefSettingKey] = "master"
	if err := server.store.SaveProject(project); err != nil {
		t.Fatal(err)
	}

	invalid := importRequest(projectID)
	invalid.Session.BaseRef = "no-such-ref"
	if code, reason := postForError(t, server, "/sessions/import", invalid); code != stdhttp.StatusBadRequest {
		t.Fatalf("invalid base ref = %d %q", code, reason)
	}
	if left, err := server.sessionManager.List(); err != nil || len(left) != 0 {
		t.Fatalf("sessions = %d, %v", len(left), err)
	}

	var out importSessionResponse
	if code := callJSON(t, server, stdhttp.MethodPost, "/sessions/import", importRequest(projectID), &out); code != stdhttp.StatusCreated {
		t.Fatalf("status = %d", code)
	}
	wt, err := server.store.GetSessionWorktree(out.ID)
	if err != nil || wt == nil {
		t.Fatalf("worktree = %+v, %v", wt, err)
	}
	if err := server.discardImportedSession(out.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Errorf("worktree folder is left: %v", err)
	}
	if _, err := server.sessionManager.Get(out.ID); err == nil {
		t.Error("session is left")
	}
}
