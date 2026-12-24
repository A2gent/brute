package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

func awaitActivityPublish(t *testing.T, server *Server, sessionID string, event ChatStreamEvent) {
	t.Helper()
	server.publishSessionEvent(sessionID, event)
}

func TestWaitingTreeHoldsSlotUntilAllChildrenWait(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	server.activity().delay = activityTestDelay
	setConcurrencyWithoutResume(t, server, concurrencyConfig{})
	root := newProjectSession(t, manager, projectID, "")
	child := newProjectSession(t, manager, projectID, root.ID)
	if !server.reserveSessionSlot(root) || !server.reserveSessionSlot(child) {
		t.Fatal("tree sessions were not admitted")
	}

	awaitActivityPublish(t, server, root.ID, runtimeToolStarted("root-tool", "Bash", `{}`))
	awaitActivityCondition(t, time.Second, "root waits", func() bool {
		return server.activity().waitingPayload(root.ID) != nil
	})
	usage := server.currentConcurrencyUsage()
	if usage.Running != 1 || usage.Waiting != 0 {
		t.Fatalf("usage with busy child = running %d waiting %d, want 1/0", usage.Running, usage.Waiting)
	}

	awaitActivityPublish(t, server, child.ID, runtimeToolStarted("child-tool", "wait_until", `{}`))
	awaitActivityCondition(t, time.Second, "child waits", func() bool {
		return server.activity().waitingPayload(child.ID) != nil
	})
	usage = server.currentConcurrencyUsage()
	if usage.Running != 0 || usage.Waiting != 1 {
		t.Fatalf("usage with all waiting = running %d waiting %d, want 0/1", usage.Running, usage.Waiting)
	}
	if item := server.sessionListItem(root); item.Waiting == nil || item.Waiting.Tool != "Bash" {
		t.Fatalf("root list row waiting = %+v, want Bash", item.Waiting)
	}

	awaitActivityPublish(t, server, child.ID, ChatStreamEvent{Type: "assistant_delta", TurnID: "turn", Delta: "child resumed"})
	awaitActivityCondition(t, time.Second, "child un-parks", func() bool {
		return server.activity().waitingPayload(child.ID) == nil
	})
	usage = server.currentConcurrencyUsage()
	if usage.Running != 1 || usage.Waiting != 0 {
		t.Fatalf("usage after child resumes = running %d waiting %d, want 1/0", usage.Running, usage.Waiting)
	}
}

func TestDelegationWithoutTrackedChildIsBusy(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	server.activity().delay = activityTestDelay
	setConcurrencyWithoutResume(t, server, concurrencyConfig{})
	root := newProjectSession(t, manager, projectID, "")
	if !server.reserveSessionSlot(root) {
		t.Fatal("root was not admitted")
	}

	awaitActivityPublish(t, server, root.ID, runtimeToolStarted("delegate", "mcp__brute__delegate_to_agent", `{"agent_id":"dev"}`))
	assertActivityConditionStaysFalse(t, 8*activityTestDelay, "delegation without child waiting", func() bool {
		return server.activity().waitingPayload(root.ID) != nil
	})
	if usage := server.currentConcurrencyUsage(); usage.Running != 1 || usage.Waiting != 0 {
		t.Fatalf("usage without child = running %d waiting %d, want 1/0", usage.Running, usage.Waiting)
	}

	server.applyActivityResult(server.activity().registerChild("remote-child", root.ID))
	server.applyActivityResult(server.activity().apply("remote-child", runtimeToolStarted("child-tool", "Bash", `{}`), ""))
	awaitActivityCondition(t, time.Second, "parent and child wait", func() bool {
		return server.activity().waitingPayload(root.ID) != nil && server.activity().waitingPayload("remote-child") != nil
	})
	if usage := server.currentConcurrencyUsage(); usage.Running != 0 || usage.Waiting != 1 {
		t.Fatalf("usage with waiting delegated tree = running %d waiting %d, want 0/1", usage.Running, usage.Waiting)
	}
	server.applyActivityResult(server.activity().drop("remote-child"))
	if payload := server.activity().waitingPayload(root.ID); payload != nil {
		t.Fatalf("delegation parent still waiting after child ended: %+v", payload)
	}
}

func TestConcurrencyFreeSlotsFormula(t *testing.T) {
	cases := []struct {
		limit, waitingLimit, running, waiting int
		free                                  int
		full                                  bool
	}{
		{1, 0, 0, 0, 1, false},
		{1, 0, 0, 1, 1, false},
		{1, 0, 0, 5, 1, false},
		{1, 0, 1, 0, 0, true},
		{1, 1, 0, 0, 1, false},
		{1, 1, 0, 1, 0, true},
		{1, 1, 1, 0, 0, true},
		{2, 0, 1, 5, 1, false},
		{2, 0, 2, 0, 0, true},
		{2, 3, 1, 2, 1, false},
		{2, 3, 0, 3, 0, true},
		{2, 3, 2, 1, 0, true},
		{0, 2, 5, 1, 0, false},
		{0, 2, 0, 2, 0, true},
		{0, 0, 5, 5, 0, false},
	}
	for _, tc := range cases {
		if got := concurrencyFreeSlots(tc.limit, tc.waitingLimit, tc.running, tc.waiting); got != tc.free {
			t.Errorf("free(%d,%d,%d,%d) = %d, want %d", tc.limit, tc.waitingLimit, tc.running, tc.waiting, got, tc.free)
		}
		if got := concurrencyScopeFull(tc.limit, tc.waitingLimit, tc.running, tc.waiting); got != tc.full {
			t.Errorf("full(%d,%d,%d,%d) = %v, want %v", tc.limit, tc.waitingLimit, tc.running, tc.waiting, got, tc.full)
		}
	}
}

func TestAdmissionBlockReasonUsesSeparateWaitingLimits(t *testing.T) {
	cfg := concurrencyConfig{
		MaxSessions:          2,
		MaxWaitingSessions:   3,
		ProjectLimits:        map[string]int{"p": 2},
		ProjectWaitingLimits: map[string]int{"p": 2, "wait-only": 1},
		Queues:               []sessionQueueConfig{{Name: "q", Limit: 2, WaitingLimit: 1}},
	}
	underLimits := concurrencyUsage{
		Running:         1,
		Projects:        map[string]int{"p": 1},
		Queues:          map[string]int{"q": 1},
		Waiting:         1,
		WaitingProjects: map[string]int{"p": 1},
		WaitingQueues:   map[string]int{"q": 0},
	}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p"}, cfg, underLimits, ""); got != "" {
		t.Fatalf("project under limits blocked: %q", got)
	}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p", queueName: "q"}, cfg, underLimits, ""); got != "" {
		t.Fatalf("named queue under limits blocked: %q", got)
	}
	globalWaitingFull := concurrencyUsage{Running: 0, Waiting: 3}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p"}, cfg, globalWaitingFull, ""); got != "global waiting session limit reached" {
		t.Fatalf("global waiting 3/3 = %q, want waiting limit reached", got)
	}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p", queueName: "q"}, cfg, globalWaitingFull, ""); got != "global waiting session limit reached" {
		t.Fatalf("named queue global waiting check = %q, want waiting limit reached", got)
	}
	projectWaitingFull := concurrencyUsage{
		Projects:        map[string]int{"p": 0},
		WaitingProjects: map[string]int{"p": 2},
	}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p"}, cfg, projectWaitingFull, ""); got != "project waiting session limit reached" {
		t.Fatalf("project waiting 2/2 = %q, want waiting limit reached", got)
	}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p", queueName: "q"}, cfg, projectWaitingFull, ""); got != "" {
		t.Fatalf("named queue ignores project waiting limit: %q", got)
	}
	waitOnlyFull := concurrencyUsage{WaitingProjects: map[string]int{"wait-only": 1}}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "wait-only"}, cfg, waitOnlyFull, ""); got != "project waiting session limit reached" {
		t.Fatalf("wait-only project = %q, want waiting limit reached", got)
	}
	queueWaitingFull := concurrencyUsage{
		Queues:        map[string]int{"q": 0},
		WaitingQueues: map[string]int{"q": 1},
	}
	if got := admissionBlockReason(sessionSlotInfo{projectID: "p", queueName: "q"}, cfg, queueWaitingFull, ""); got != "queue q waiting limit reached" {
		t.Fatalf("named queue waiting 1/1 = %q, want waiting limit reached", got)
	}
}

func TestWaitingFreesSlotWhenWaitingLimitUnset(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	server.activity().delay = activityTestDelay
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxSessions: 1})
	first := newProjectSession(t, manager, projectID, "")
	second := newProjectSession(t, manager, projectID, "")
	if !server.reserveSessionSlot(first) {
		t.Fatal("first session was not admitted")
	}
	awaitActivityPublish(t, server, first.ID, runtimeToolStarted("t", "Bash", `{}`))
	awaitActivityCondition(t, time.Second, "first waits", func() bool {
		return server.activity().waitingPayload(first.ID) != nil
	})
	usage := server.currentConcurrencyUsage()
	if usage.Running != 0 || usage.Waiting != 1 {
		t.Fatalf("usage = running %d waiting %d, want 0/1", usage.Running, usage.Waiting)
	}
	if !server.reserveSessionSlot(second) {
		t.Fatal("second session was blocked while first waits and waiting limit is unset")
	}
}

func TestWaitingLimitBlocksAdmission(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	server.activity().delay = activityTestDelay
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxSessions: 2, MaxWaitingSessions: 2})
	first := newProjectSession(t, manager, projectID, "")
	second := newProjectSession(t, manager, projectID, "")
	if !server.reserveSessionSlot(first) || !server.reserveSessionSlot(second) {
		t.Fatal("initial sessions were not admitted")
	}
	awaitActivityPublish(t, server, first.ID, runtimeToolStarted("a", "Bash", `{}`))
	awaitActivityPublish(t, server, second.ID, runtimeToolStarted("b", "Bash", `{}`))
	awaitActivityCondition(t, time.Second, "both sessions wait", func() bool {
		return server.activity().waitingPayload(first.ID) != nil && server.activity().waitingPayload(second.ID) != nil
	})
	third := newProjectSession(t, manager, projectID, "")
	if server.reserveSessionSlot(third) {
		t.Fatal("third session admitted past waiting limit 2")
	}
	awaitActivityPublish(t, server, first.ID, ChatStreamEvent{Type: "assistant_delta", TurnID: "turn", Delta: "back"})
	awaitActivityCondition(t, time.Second, "first returns", func() bool {
		return server.activity().waitingPayload(first.ID) == nil
	})
	if !server.reserveSessionSlot(third) {
		t.Fatal("third session was not admitted once waiting dropped below limit")
	}
	fourth := newProjectSession(t, manager, projectID, "")
	if server.reserveSessionSlot(fourth) {
		t.Fatal("fourth session admitted past running limit 2")
	}
}

func TestPendingNamedQueueSlotsUsesWaitingLimit(t *testing.T) {
	cfg := concurrencyConfig{Queues: []sessionQueueConfig{{Name: "q", Limit: 2, WaitingLimit: 0}}}
	queued := []*session.Session{
		{ID: "q1", Metadata: map[string]interface{}{sessionQueueNameKey: "q"}},
		{ID: "q2", Metadata: map[string]interface{}{sessionQueueNameKey: "q"}},
	}
	usage := concurrencyUsage{Queues: map[string]int{"q": 1}, WaitingQueues: map[string]int{"q": 5}}
	if got := pendingNamedQueueSlots(cfg, usage, map[string]int{}, queued, ""); got != 1 {
		t.Fatalf("pending slots with unlimited waiting = %d, want 1", got)
	}
	cfg.Queues[0].WaitingLimit = 2
	usage = concurrencyUsage{Queues: map[string]int{"q": 0}, WaitingQueues: map[string]int{"q": 2}}
	if got := pendingNamedQueueSlots(cfg, usage, map[string]int{}, queued, ""); got != 0 {
		t.Fatalf("pending slots at waiting limit = %d, want 0", got)
	}
	usage = concurrencyUsage{Queues: map[string]int{"q": 0}, WaitingQueues: map[string]int{"q": 1}}
	if got := pendingNamedQueueSlots(cfg, usage, map[string]int{}, queued, ""); got != 2 {
		t.Fatalf("pending slots below waiting limit = %d, want 2", got)
	}
}

func TestNormalizeConcurrencyConfigPreservesWaitingLimits(t *testing.T) {
	cfg, err := normalizeConcurrencyConfig(concurrencyConfig{
		MaxSessions:          5,
		MaxWaitingSessions:   12,
		ProjectLimits:        map[string]int{"p1": 3, "p2": 0},
		ProjectWaitingLimits: map[string]int{"p1": 4, "p2": 6, "p3": -1},
		Queues: []sessionQueueConfig{
			{Name: "browser", Limit: 1, WaitingLimit: 2},
			{Name: "build", Limit: 2, WaitingLimit: -5},
		},
	})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if cfg.MaxSessions != 5 || cfg.MaxWaitingSessions != 12 {
		t.Fatalf("global limits = %d/%d, want 5/12", cfg.MaxSessions, cfg.MaxWaitingSessions)
	}
	if cfg.ProjectLimits["p1"] != 3 || len(cfg.ProjectLimits) != 1 {
		t.Fatalf("project limits = %+v, want p1:3", cfg.ProjectLimits)
	}
	if cfg.ProjectWaitingLimits["p1"] != 4 || cfg.ProjectWaitingLimits["p2"] != 6 || len(cfg.ProjectWaitingLimits) != 2 {
		t.Fatalf("project waiting limits = %+v, want p1:4 p2:6", cfg.ProjectWaitingLimits)
	}
	if len(cfg.Queues) != 2 || cfg.Queues[0].WaitingLimit != 2 || cfg.Queues[1].WaitingLimit != 0 {
		t.Fatalf("queues = %+v, want browser waiting 2 and build waiting 0", cfg.Queues)
	}
}

func TestWaitingPayloadListResponseAndCatalog(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	server.activity().delay = activityTestDelay
	sess := newProjectSession(t, manager, projectID, "")
	hub := server.catalogHub()
	hub.mu.Lock()
	cursor := hub.cursorLocked()
	hub.mu.Unlock()
	sub := hub.subscribe(projectID, cursor, true)
	defer hub.unsubscribe(sub)
	readCatalogEvent(t, sub.events)

	awaitActivityPublish(t, server, sess.ID, runtimeToolStarted("t", "mcp__brute__wait_until", `{}`))
	var event SessionCatalogEvent
	deadline := time.Now().Add(2 * time.Second)
	for event.Session == nil || event.Session.Waiting == nil {
		if time.Now().After(deadline) {
			t.Fatalf("catalog event without waiting: %+v", event)
		}
		select {
		case event = <-sub.events:
		case <-time.After(10 * time.Millisecond):
		}
	}
	if event.SessionID != sess.ID || event.Session.Waiting.Tool != "wait_until" {
		t.Fatalf("catalog waiting payload = %+v", event.Session.Waiting)
	}
	if _, err := time.Parse(time.RFC3339, event.Session.Waiting.Since); err != nil {
		t.Fatalf("waiting since %q is not RFC3339: %v", event.Session.Waiting.Since, err)
	}
	item := server.sessionListItem(sess)
	if item.Waiting == nil || item.Waiting.Tool != "wait_until" {
		t.Fatalf("list row waiting = %+v, want wait_until", item.Waiting)
	}
	response := server.sessionToResponse(sess)
	if response.Waiting == nil || response.Waiting.Tool != "wait_until" {
		t.Fatalf("session response waiting = %+v, want wait_until", response.Waiting)
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"waiting":{"tool":"wait_until","since":"`) {
		t.Fatalf("list row json missing waiting: %s", encoded)
	}
	sess.SetStatus(session.StatusCompleted)
	completed := server.sessionListItem(sess)
	if completed.Waiting != nil {
		t.Fatalf("completed session still reports waiting: %+v", completed.Waiting)
	}
	encoded, err = json.Marshal(completed)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"waiting"`) {
		t.Fatalf("completed list row json includes waiting: %s", encoded)
	}
}

func TestJobSessionListReportsWaiting(t *testing.T) {
	server, manager, _ := newNamedQueueProjectServer(t, nil)
	server.activity().delay = activityTestDelay
	now := time.Now()
	job := &storage.RecurringJob{ID: "job-waiting", Name: "Loop", ScheduleCron: "0 0 * * *", CreatedAt: now, UpdatedAt: now}
	if err := server.store.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	sess, err := manager.CreateWithJob("build", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	awaitActivityPublish(t, server, sess.ID, runtimeToolStarted("t", "Bash", `{}`))
	awaitActivityCondition(t, time.Second, "job session waits", func() bool {
		return server.activity().waitingPayload(sess.ID) != nil
	})

	route := chi.NewRouteContext()
	route.URLParams.Add("jobID", job.ID)
	request := httptest.NewRequest(http.MethodGet, "/jobs/"+job.ID+"/sessions", nil)
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, route))
	recorder := httptest.NewRecorder()
	server.handleListJobSessions(recorder, request)

	var items []SessionListItem
	if err := json.Unmarshal(recorder.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	if len(items) != 1 || items[0].Waiting == nil || items[0].Waiting.Tool != "Bash" {
		t.Fatalf("job session rows = %+v, want one row waiting for Bash", items)
	}
}
