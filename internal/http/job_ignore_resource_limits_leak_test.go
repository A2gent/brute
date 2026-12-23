package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/session"
	"github.com/go-chi/chi/v5"
)

func assertLeftQueueWithoutExemption(t *testing.T, server *Server, manager *session.Manager, sessionID string, want session.Status) {
	t.Helper()
	sess, err := manager.Get(sessionID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if sess.Status != want {
		t.Fatalf("status = %s, want %s", sess.Status, want)
	}
	if _, ok := sess.Metadata[jobs.SessionIgnoreResourceLimitsKey]; ok {
		t.Fatalf("session left the queue with %s still set", jobs.SessionIgnoreResourceLimitsKey)
	}
	if server.reserveSessionSlot(sess) {
		t.Fatal("follow-up chat turn skipped the resource limit after the loop run never started")
	}
}

func saveExemptQueuedSession(t *testing.T, manager *session.Manager, projectID string) *session.Session {
	t.Helper()
	sess := saveNamedQueueSession(t, manager, projectID, "")
	sess.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
	if err := manager.Save(sess); err != nil {
		t.Fatalf("save exempt queued session: %v", err)
	}
	return sess
}

func TestLoopPrepareFailureDropsExemptionForFollowUps(t *testing.T) {
	server, manager, projectID, _, _ := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	job := saveResourceLimitLoop(t, server, projectID, true, true)
	job.TaskPromptSource = jobs.TaskPromptSourceFile
	job.TaskPromptFile = filepath.Join(t.TempDir(), "missing.md")

	prepared, err := server.prepareJobExecution(job, nil, nil)
	if err != nil {
		t.Fatalf("prepare loop: %v", err)
	}
	if prepared.sess == nil || prepared.exec.Status != "failed" {
		t.Fatalf("prepare did not fail on the missing task file: %+v", prepared.exec)
	}
	assertLeftQueueWithoutExemption(t, server, manager, prepared.sess.ID, session.StatusFailed)
}

func TestSerialQueuedLoopWithoutPromptDropsExemptionForFollowUps(t *testing.T) {
	server, manager, projectID, _, _ := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	sess, err := manager.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued session: %v", err)
	}
	sess.ProjectID = &projectID
	sess.Metadata = map[string]interface{}{
		sessionQueueModeMetadataKey:         sessionQueueModeSerial,
		sessionQueueAutoStartKey:            true,
		jobs.SessionIgnoreResourceLimitsKey: true,
	}
	if err := manager.Save(sess); err != nil {
		t.Fatalf("save queued session: %v", err)
	}

	server.runSerialQueuedSession(context.Background(), sess.ID)
	assertLeftQueueWithoutExemption(t, server, manager, sess.ID, session.StatusFailed)
	assertLastMessageContains(t, manager, sess.ID, "no initial user message")
}

func TestSerialQueuedLoopWorktreeFailureDropsExemptionForFollowUps(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, map[string]string{projectWorktreesEnabledSettingKey: "true"})
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	sess := saveExemptQueuedSession(t, manager, projectID)

	server.runSerialQueuedSession(context.Background(), sess.ID)
	assertLeftQueueWithoutExemption(t, server, manager, sess.ID, session.StatusFailed)
	assertLastMessageContains(t, manager, sess.ID, "failed to create worktree")
}

func TestDismissedQueuedLoopDropsExemptionForFollowUps(t *testing.T) {
	server, manager, projectID, _, _ := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	sess := saveExemptQueuedSession(t, manager, projectID)

	if !server.dismissNeverStartedQueuedSession(context.Background(), sess.ID, time.Now()) {
		t.Fatal("queued loop was not dismissed")
	}
	assertLeftQueueWithoutExemption(t, server, manager, sess.ID, session.StatusDismissed)
}

func TestRunNowOnQueuedLoopDropsExemptionForFollowUps(t *testing.T) {
	server, manager, projectID, _, _ := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	sess := saveExemptQueuedSession(t, manager, projectID)
	sess.Metadata[session.RunModeDecisionKey] = session.RunModeDecision{Label: "write", Confidence: 0.9, Source: "jev"}
	if err := manager.Save(sess); err != nil {
		t.Fatalf("save run-mode decision: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/sessions/"+sess.ID+"/run-mode", strings.NewReader(`{"queue_mode":"now"}`))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("sessionID", sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	server.handleOverrideSessionRunMode(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("run now status = %d body=%s", rec.Code, rec.Body.String())
	}
	assertLeftQueueWithoutExemption(t, server, manager, sess.ID, session.StatusRunning)
}

func TestCompletingQueuedLoopDropsExemptionForFollowUps(t *testing.T) {
	server, manager, projectID, _, _ := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	sess := saveExemptQueuedSession(t, manager, projectID)

	req := httptest.NewRequest(http.MethodPost, "/sessions/"+sess.ID+"/archive", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("sessionID", sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	server.handleArchiveSession(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete status = %d body=%s", rec.Code, rec.Body.String())
	}
	assertLeftQueueWithoutExemption(t, server, manager, sess.ID, session.StatusDismissed)
}

func jobHandlerCall(t *testing.T, handler http.HandlerFunc, method, jobID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/jobs/"+jobID, strings.NewReader(body))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("jobID", jobID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("%s %s status = %d body=%s", method, jobID, rec.Code, rec.Body.String())
	}
	return rec
}

func jobFieldFromResponse(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	var fields map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode job response: %v", err)
	}
	value, ok := fields["ignore_resource_limits"].(bool)
	if !ok {
		t.Fatalf("response has no boolean ignore_resource_limits: %s", rec.Body.String())
	}
	return value
}

func TestLoopIgnoreResourceLimitsSurvivesJobHandlers(t *testing.T) {
	server, store := newBruteHTTPProxyTestServer(t)
	created := httptest.NewRecorder()
	server.handleCreateJob(created, httptest.NewRequest(http.MethodPost, "/jobs", strings.NewReader(
		`{"name":"Cleanup","task_prompt":"clean","schedule_text":"hourly","schedule_cron":"0 * * * *","enabled":true,"ignore_resource_limits":true}`)))
	if created.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", created.Code, created.Body.String())
	}
	var resp JobResponse
	if err := json.Unmarshal(created.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if !jobFieldFromResponse(t, created) {
		t.Fatal("create response lost ignore_resource_limits")
	}

	if !jobFieldFromResponse(t, jobHandlerCall(t, server.handleGetJob, http.MethodGet, resp.ID, "")) {
		t.Fatal("get response lost ignore_resource_limits")
	}
	if !jobFieldFromResponse(t, jobHandlerCall(t, server.handleUpdateJob, http.MethodPut, resp.ID, `{"name":"Cleanup renamed"}`)) {
		t.Fatal("update without the field cleared ignore_resource_limits")
	}
	if stored, err := store.GetJob(resp.ID); err != nil || !stored.IgnoreResourceLimits {
		t.Fatalf("stored job after update without the field: %+v err=%v", stored, err)
	}

	if jobFieldFromResponse(t, jobHandlerCall(t, server.handleUpdateJob, http.MethodPut, resp.ID, `{"ignore_resource_limits":false}`)) {
		t.Fatal("update with ignore_resource_limits=false kept the option")
	}
	if stored, err := store.GetJob(resp.ID); err != nil || stored.IgnoreResourceLimits {
		t.Fatalf("stored job after update to false: %+v err=%v", stored, err)
	}
}

func TestRecurringJobsToolCreateIgnoresResourceLimitsField(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"cron\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"0 * * * *\"}]}]}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	server, sess := newCatalogStartTestServer(t, provider.URL, "")
	ctx := context.WithValue(context.Background(), "session_id", sess.ID)

	result, err := newRecurringJobsTool(server).Execute(ctx, json.RawMessage(`{"action":"create","name":"Cleanup","schedule_text":"hourly","task_prompt":"clean","ignore_resource_limits":true}`))
	if err != nil {
		t.Fatalf("create through tool: %v", err)
	}
	if !result.Success {
		t.Fatalf("create through tool failed: %s", result.Error)
	}
	var created struct {
		Job map[string]interface{} `json:"job"`
	}
	if err := json.Unmarshal([]byte(result.Output), &created); err != nil {
		t.Fatalf("decode tool output: %v", err)
	}
	if value, ok := created.Job["ignore_resource_limits"].(bool); !ok || value {
		t.Fatalf("tool output ignore_resource_limits = %#v, want false: %s", created.Job["ignore_resource_limits"], result.Output)
	}
	listed, err := server.store.ListJobs()
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	found := false
	for _, job := range listed {
		if job.Name != "Cleanup" {
			continue
		}
		found = true
		if job.IgnoreResourceLimits {
			t.Fatal("agent tool granted the resource-limit exemption on create")
		}
	}
	if !found {
		t.Fatal("tool did not persist the Cleanup job")
	}
}

func assertLastMessageContains(t *testing.T, manager *session.Manager, sessionID, want string) {
	t.Helper()
	sess, err := manager.Get(sessionID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if got := lastAssistantContent(sess); !strings.Contains(got, want) {
		t.Fatalf("early failure message = %q, want it to contain %q", got, want)
	}
}
