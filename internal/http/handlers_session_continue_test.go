package http

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func continueSessionsForTest(t *testing.T, server *Server, ids ...string) QueueSessionsMutationResponse {
	t.Helper()
	body, err := json.Marshal(QueueSessionsRequest{SessionIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	rec := postPendingTest(server, "/sessions/queue/continue", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("continue: %d %s", rec.Code, rec.Body.String())
	}
	var resp QueueSessionsMutationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestContinueSessionsRunsStoppedSessions(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	paused := savePendingTestSession(t, server, session.StatusPaused, "task one")
	failed := savePendingTestSession(t, server, session.StatusFailed, "task two", "partial", "Continue")
	completed := savePendingTestSession(t, server, session.StatusCompleted, "task three", "answer")

	resp := continueSessionsForTest(t, server, paused.ID, failed.ID, completed.ID)
	if want := []string{paused.ID, failed.ID, completed.ID}; !reflect.DeepEqual(resp.Updated, want) || len(resp.Skipped) != 0 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	for _, id := range resp.Updated {
		done := waitPendingTestSession(t, server, id, func(sess *session.Session) bool {
			return lastMessageIs("assistant")(sess) && countUserMessages(sess, "Continue") == 1
		})
		if sessionAwaitsAdmission(done) {
			t.Fatalf("session %s kept its queue marker", id)
		}
	}
}

func TestContinueSessionsSkipsSessionsThatCannotContinue(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	question := savePendingTestSession(t, server, session.StatusInputRequired, "task")
	running := savePendingTestSession(t, server, session.StatusRunning, "task")
	queued := savePendingTestSession(t, server, session.StatusQueued, "task")
	archived := savePendingTestSession(t, server, session.StatusPaused, "task")
	now := time.Now()
	archived.Metadata = storage.SetSessionMetadataTime(archived.Metadata, storage.SessionArchivedAtKey, &now)
	if err := server.sessionManager.Save(archived); err != nil {
		t.Fatal(err)
	}

	ids := []string{question.ID, running.ID, queued.ID, archived.ID, "missing"}
	resp := continueSessionsForTest(t, server, ids...)
	if len(resp.Updated) != 0 || !reflect.DeepEqual(resp.Skipped, ids) {
		t.Fatalf("unexpected response: %+v", resp)
	}
	for _, id := range ids[:4] {
		sess, err := server.sessionManager.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if countUserMessages(sess, "Continue") != 0 {
			t.Fatalf("skipped session %s was changed", id)
		}
	}
}
