package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/A2gent/brute/internal/session"
	"github.com/go-chi/chi/v5"
)

func TestCancelSessionStopsDelegationStartedWhileStopping(t *testing.T) {
	server := newMCPBridgeTestServer(t)
	sess, err := server.sessionManager.Create("test-agent")
	if err != nil {
		t.Fatal(err)
	}
	sess.SetStatus(session.StatusRunning)
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	jobCtx, cancelJob := context.WithCancel(t.Context())
	defer cancelJob()
	server.registerActiveSessionRun(sess.ID, func() {
		server.delegationJobs.add(&delegationJob{id: "job-late", parentSessionID: sess.ID, cancel: cancelJob, done: make(chan struct{}), childReady: make(chan struct{})})
		sess.SetStatus(session.StatusPaused)
		if err := server.sessionManager.Save(sess); err != nil {
			t.Error(err)
		}
	})
	route := chi.NewRouteContext()
	route.URLParams.Add("sessionID", sess.ID)
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+sess.ID+"/cancel", nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	rec := httptest.NewRecorder()
	server.handleCancelSession(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if jobCtx.Err() == nil {
		t.Fatal("delegation started during the stop kept running")
	}
}
