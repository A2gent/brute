package http

import (
	"encoding/json"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func setLowDiskForTest(server *Server, low *atomic.Bool) {
	server.concurrencyState().diskLow = func(string) bool { return low.Load() }
}

func TestLowDiskHoldsQueueUntilSpaceIsFreed(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	var low atomic.Bool
	low.Store(true)
	setLowDiskForTest(server, &low)
	sess := savePendingTestSession(t, server, session.StatusPaused, "task")
	if err := server.queueSessionInProject(sess); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for !server.concurrencyState().lowDiskHeld.Load() {
		if time.Now().After(deadline) {
			t.Fatal("queue did not report the held session")
		}
		time.Sleep(5 * time.Millisecond)
	}
	held, err := server.sessionManager.Get(sess.ID)
	if err != nil || held.Status != session.StatusQueued {
		t.Fatalf("session must stay queued on a full disk: %+v %v", held, err)
	}

	low.Store(false)
	server.resumeQueuesAfterLowDisk()
	waitPendingTestSession(t, server, sess.ID, lastMessageIs("assistant"))
}

func TestFreedDiskRequeuesOnlySessionsPausedByIt(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	var low atomic.Bool
	low.Store(true)
	setLowDiskForTest(server, &low)
	mark := func(sess *session.Session) *session.Session {
		sess.Metadata[agent.LowDiskPausedKey] = true
		if err := server.sessionManager.Save(sess); err != nil {
			t.Fatal(err)
		}
		return sess
	}
	marked := mark(savePendingTestSession(t, server, session.StatusPaused, "task", "Session paused - low disk space"))
	stoppedByUser := savePendingTestSession(t, server, session.StatusPaused, "task")
	child := savePendingTestSession(t, server, session.StatusPaused, "task")
	child.ParentID = &stoppedByUser.ID
	mark(child)
	archived := savePendingTestSession(t, server, session.StatusPaused, "task")
	now := time.Now()
	archived.Metadata = storage.SetSessionMetadataTime(archived.Metadata, storage.SessionArchivedAtKey, &now)
	mark(archived)

	server.resumeQueuesAfterLowDisk()
	if sess, err := server.sessionManager.Get(marked.ID); err != nil || sess.Status != session.StatusPaused {
		t.Fatalf("session must stay paused while the disk is full: %+v %v", sess, err)
	}

	low.Store(false)
	server.resumeQueuesAfterLowDisk()
	done := waitPendingTestSession(t, server, marked.ID, lastMessageIs("assistant"))
	if marker, _ := done.Metadata[agent.LowDiskPausedKey].(bool); marker {
		t.Fatal("a restarted session kept its low disk marker")
	}
	for _, id := range []string{stoppedByUser.ID, child.ID, archived.ID} {
		if sess, err := server.sessionManager.Get(id); err != nil || sess.Status != session.StatusPaused {
			t.Fatalf("session %s must stay paused: %+v %v", id, sess, err)
		}
	}
}

func TestRequeueSessionsUsesProjectQueue(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	var low atomic.Bool
	low.Store(true)
	setLowDiskForTest(server, &low)
	projectID := "project-requeue"
	if err := server.store.SaveProject(&storage.Project{ID: projectID, Name: projectID, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	paused := savePendingTestSession(t, server, session.StatusPaused, "task")
	paused.ProjectID = &projectID
	paused.Metadata[sessionQueuePausedKey] = true
	if err := server.sessionManager.Save(paused); err != nil {
		t.Fatal(err)
	}
	running := savePendingTestSession(t, server, session.StatusRunning, "task")

	body, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{paused.ID, running.ID}})
	rec := postPendingTest(server, "/sessions/queue/requeue", string(body))
	var resp QueueSessionsMutationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("requeue: %d %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(resp.Updated, []string{paused.ID}) || !reflect.DeepEqual(resp.Skipped, []string{running.ID}) {
		t.Fatalf("unexpected response: %+v", resp)
	}
	queued, err := server.sessionManager.Get(paused.ID)
	if err != nil {
		t.Fatal(err)
	}
	if queued.Status != session.StatusQueued || sessionIsQueuePaused(queued) || serialQueueScopeForSession(queued) != projectID {
		t.Fatalf("session is not in its project queue: status=%s scope=%s", queued.Status, serialQueueScopeForSession(queued))
	}
}
