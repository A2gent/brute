package http

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/hooks"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func saveAgentHook(t *testing.T, store storage.Store, id string, projectID *string) *storage.RecurringJob {
	t.Helper()
	now := time.Now()
	job := &storage.RecurringJob{ID: id, Name: id, TaskPrompt: "continue", TaskPromptSource: "text", Enabled: true, ProjectID: projectID,
		TriggerType: jobTriggerWebhook, TriggerSource: hooks.SourceAgent, TriggerEvents: hooks.TypeSessionCompleted,
		TriggerCondition: "answered no by the test classifier", CreatedAt: now, UpdatedAt: now}
	if err := store.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	return job
}

func saveProject(t *testing.T, store storage.Store, id string) *string {
	t.Helper()
	now := time.Now()
	if err := store.SaveProject(&storage.Project{ID: id, Name: id, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return &id
}

func finishTestSession(t *testing.T, server *Server, status session.Status, setup func(*session.Session)) *session.Session {
	t.Helper()
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	sess.AddUserMessage("write the report")
	sess.AddAssistantMessage("report is ready", nil)
	if setup != nil {
		setup(sess)
	}
	sess.SetStatus(status)
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func hookRunCount(t *testing.T, store storage.Store, jobID string, want int, wait time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		execs, err := store.ListJobExecutions(jobID, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(execs) >= want && want > 0 || time.Now().After(deadline) {
			return len(execs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFinishedSessionFiresAgentHookOnce(t *testing.T) {
	server, store := newHookTestServer(t)
	saveAgentHook(t, store, "after-session", nil)

	sess := finishTestSession(t, server, session.StatusCompleted, nil)
	sess.Summary = "saved again after completion"
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	if got := hookRunCount(t, store, "after-session", 1, agentHookSettleDelay+3*time.Second); got != 1 {
		t.Fatalf("runs = %d, want 1", got)
	}
	server.dispatchAgentHooks(sess.ID)
	if got := hookRunCount(t, store, "after-session", 0, 200*time.Millisecond); got != 1 {
		t.Fatalf("repeated completion of one turn ran the hook %d times", got)
	}
}

func TestCancelledSessionDoesNotFireAgentHook(t *testing.T) {
	server, store := newHookTestServer(t)
	job := saveAgentHook(t, store, "on-failure", nil)
	job.TriggerEvents = ""
	if err := store.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	sess := finishTestSession(t, server, session.StatusFailed, nil)
	sess.SetStatus(session.StatusPaused)
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	if got := hookRunCount(t, store, job.ID, 0, agentHookSettleDelay+300*time.Millisecond); got != 0 {
		t.Fatalf("cancelled session ran the hook %d times", got)
	}
}

func TestAgentHookSkipsLoopsSubagentsAndOtherProjects(t *testing.T) {
	server, store := newHookTestServer(t)
	mine, other := saveProject(t, store, "mine"), saveProject(t, store, "other")
	job := saveAgentHook(t, store, "chained", mine)
	parent := finishTestSession(t, server, session.StatusPaused, nil)

	skipped := map[string]func(*session.Session){
		"own session":     func(s *session.Session) { s.ProjectID, s.JobID = mine, &job.ID },
		"descendant":      func(s *session.Session) { s.ProjectID = mine; s.SetHookChain([]string{"first", job.ID}) },
		"sub-agent":       func(s *session.Session) { s.ProjectID, s.ParentID = mine, &parent.ID },
		"other project":   func(s *session.Session) { s.ProjectID = other },
		"without project": nil,
	}
	for name, setup := range skipped {
		server.dispatchAgentHooks(finishTestSession(t, server, session.StatusCompleted, setup).ID)
		if got := hookRunCount(t, store, job.ID, 0, 150*time.Millisecond); got != 0 {
			t.Fatalf("%s triggered the hook", name)
		}
	}
	server.dispatchAgentHooks(finishTestSession(t, server, session.StatusCompleted, func(s *session.Session) { s.ProjectID = mine }).ID)
	if got := hookRunCount(t, store, job.ID, 1, 3*time.Second); got != 1 {
		t.Fatalf("session of the hook's project ran it %d times, want 1", got)
	}
}

func TestAgentHookFiltersByAgentAndSourceLoop(t *testing.T) {
	server, store := newHookTestServer(t)
	source := saveAgentHook(t, store, "source", nil)
	source.Enabled = false
	if err := store.SaveJob(source); err != nil {
		t.Fatal(err)
	}
	byAgent, byDefaultAgent, byJob := saveAgentHook(t, store, "by-agent", nil), saveAgentHook(t, store, "by-default-agent", nil), saveAgentHook(t, store, "by-job", nil)
	byAgent.TriggerAgentID, byDefaultAgent.TriggerAgentID, byJob.TriggerJobID = "dev-coder", builtInHostAgentID, source.ID
	for _, job := range []*storage.RecurringJob{byAgent, byDefaultAgent, byJob} {
		if err := store.SaveJob(job); err != nil {
			t.Fatal(err)
		}
	}
	for _, setup := range []func(*session.Session){
		func(s *session.Session) { s.Metadata["unified_agent_id"] = "dev-coder" },
		func(s *session.Session) { s.Metadata["unified_agent_id"] = "dev-qa"; s.JobID = &source.ID },
		nil,
	} {
		server.dispatchAgentHooks(finishTestSession(t, server, session.StatusCompleted, setup).ID)
	}
	for _, job := range []*storage.RecurringJob{byAgent, byDefaultAgent, byJob} {
		if got := hookRunCount(t, store, job.ID, 2, 500*time.Millisecond); got != 1 {
			t.Errorf("%s ran %d times, want 1", job.ID, got)
		}
	}
}

func TestAgentHookEventCarriesResultAndChain(t *testing.T) {
	server, store := newHookTestServer(t)
	first := saveAgentHook(t, store, "first", nil)
	ev := server.agentHookEvent(finishTestSession(t, server, session.StatusCompleted, func(s *session.Session) {
		s.JobID = &first.ID
		s.SetHookChain([]string{"root"})
	}))
	var body map[string]string
	if err := json.Unmarshal(ev.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["request"] != "write the report" || body["result"] != "report is ready" || body["loop_id"] != "first" {
		t.Fatalf("event body = %v", body)
	}
	if !slices.Equal(ev.Chain, []string{"root", "first"}) {
		t.Fatalf("chain = %v", ev.Chain)
	}

	second := saveAgentHook(t, store, "second", nil)
	second.QueueSerial = true
	prepared, err := server.prepareJobExecution(second, &ev, ev.Chain)
	if err != nil || prepared.sess == nil {
		t.Fatalf("prepare: %v %+v", err, prepared)
	}
	if got := strings.Join(prepared.sess.HookChain(), ","); got != "root,first,second" {
		t.Fatalf("stored chain = %q", got)
	}
	if !strings.Contains(prepared.effectiveTaskPrompt, "report is ready") {
		t.Fatalf("prompt misses the finished session's result: %s", prepared.effectiveTaskPrompt)
	}
}

func TestUnconditionalHooksRunOncePerRoot(t *testing.T) {
	server, store := newBruteHTTPProxyTestServer(t)
	job := saveAgentHook(t, store, "once", nil)
	job.TriggerCondition, job.QueueSerial, job.UnifiedAgentID = "", true, "missing-agent"
	for _, delivery := range []string{"session-a", "session-b"} {
		server.runHookEvent(t.Context(), job, hooks.Event{Source: hooks.SourceAgent, Type: hooks.TypeSessionCompleted, DeliveryID: delivery, Root: "origin"})
	}
	if got := hookRunCount(t, store, job.ID, 0, 0); got != 1 {
		t.Fatalf("hook ran %d times for one root, want 1", got)
	}
}

func TestHookRootSurvivesCompactionButNotFollowUp(t *testing.T) {
	server, _ := newHookTestServer(t)
	sess := finishTestSession(t, server, session.StatusCompleted, func(s *session.Session) {
		s.Metadata[session.HookRootKey] = "origin"
		s.AddMessage(session.Message{Role: "user", Content: "Continue with the task", Metadata: map[string]interface{}{"synthetic_continuation": true}})
		s.AddUserMessage("write the report")
	})
	if got := server.agentHookEvent(sess).Root; got != "origin" {
		t.Fatalf("generated messages replaced the root with %q", got)
	}
	sess.AddUserMessage("now translate it")
	if got := server.agentHookEvent(sess).Root; got == "origin" {
		t.Fatal("a user's follow-up must start a new root")
	}
}

func TestRunNowFromHookSessionKeepsChain(t *testing.T) {
	server, store := newHookTestServer(t)
	hook := saveAgentHook(t, store, "caller", nil)
	caller := finishTestSession(t, server, session.StatusPaused, func(s *session.Session) { s.JobID = &hook.ID })
	chain := server.callerHookChain(context.WithValue(t.Context(), "session_id", caller.ID))
	if !slices.Equal(chain, []string{hook.ID}) {
		t.Fatalf("chain = %v", chain)
	}
}

func TestFollowUpSessionsAreNotSubAgents(t *testing.T) {
	parent := "p"
	for linkType, want := range map[string]bool{"": true, "delegation": true, "review": false, "continuation": false} {
		sess := &session.Session{ParentID: &parent, Metadata: map[string]interface{}{"link_type": linkType}}
		if got := isSubAgentSession(sess); got != want {
			t.Errorf("link_type %q: sub-agent = %v, want %v", linkType, got, want)
		}
	}
}

func TestExternalWebhookCannotFireAgentHook(t *testing.T) {
	server, store := newHookTestServer(t)
	job := saveAgentHook(t, store, "internal-only", nil)
	if res := server.dispatchHookEvent(job, nil, []byte(`{"event":"session_completed"}`)); res.Status != "ignored" {
		t.Fatalf("webhook reached an internal hook: %+v", res)
	}
}
