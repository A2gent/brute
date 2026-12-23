package http

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
)

type queueTestGate struct {
	started  chan string
	mu       sync.Mutex
	releases map[string]chan struct{}
	released map[string]bool
	markers  []string
}

func newQueueTestGate(markers ...string) *queueTestGate {
	gate := &queueTestGate{
		started:  make(chan string, 32),
		releases: make(map[string]chan struct{}, len(markers)),
		released: make(map[string]bool, len(markers)),
		markers:  markers,
	}
	for _, marker := range markers {
		gate.releases[marker] = make(chan struct{})
	}
	return gate
}

func (g *queueTestGate) releaseChannel(marker string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	ch, ok := g.releases[marker]
	if !ok {
		ch = make(chan struct{})
		g.releases[marker] = ch
	}
	return ch
}

func (g *queueTestGate) handler() func(*http.Request) {
	return func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		marker := "unknown"
		for _, candidate := range g.markers {
			if strings.Contains(text, candidate) {
				marker = candidate
				break
			}
		}
		g.started <- marker
		<-g.releaseChannel(marker)
	}
}

func (g *queueTestGate) awaitStarted(t *testing.T, within time.Duration) string {
	t.Helper()
	select {
	case marker := <-g.started:
		return marker
	case <-time.After(within):
		t.Fatal("queued session did not start")
		return ""
	}
}

func (g *queueTestGate) release(marker string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.released[marker] {
		return
	}
	g.released[marker] = true
	if ch, ok := g.releases[marker]; ok {
		close(ch)
	}
}

func (g *queueTestGate) releaseAll() {
	for _, marker := range g.markers {
		g.release(marker)
	}
}

func saveWaitingQueueSession(t *testing.T, manager *session.Manager, projectID, message string) *session.Session {
	t.Helper()
	sess, err := manager.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued session: %v", err)
	}
	id := projectID
	sess.ProjectID = &id
	sess.Metadata = map[string]interface{}{
		sessionQueueModeMetadataKey: sessionQueueModeSerial,
		sessionQueueAutoStartKey:    true,
	}
	sess.AddUserMessage(message)
	if err := manager.Save(sess); err != nil {
		t.Fatalf("save queued session: %v", err)
	}
	return sess
}

func serialQueueWorkerCount(server *Server, scope string) int {
	server.serialQueueMu.Lock()
	defer server.serialQueueMu.Unlock()
	return server.serialQueueWorkers[scope]
}

func TestQueuedSessionStartsWhileRunningWaitsAndReturnBlocksNext(t *testing.T) {
	t.Setenv("A2GENT_PARENT_PROXY_URL", "")
	t.Setenv("OPENAI_BASE_URL", "")
	gate := newQueueTestGate("work-A", "work-B", "work-C")
	server, manager, projectID := newQueueProjectServerWithProvider(t, nil, gate.handler())
	t.Cleanup(gate.releaseAll)
	server.activity().delay = activityTestDelay
	setConcurrencyWithoutResume(t, server, concurrencyConfig{ProjectLimits: map[string]int{projectID: 2}})

	a := saveWaitingQueueSession(t, manager, projectID, "work-A")
	server.triggerSerialSessionQueue(projectID)
	if got := gate.awaitStarted(t, 5*time.Second); got != "work-A" {
		t.Fatalf("first started = %q, want work-A", got)
	}
	if status := waitSessionStatus(t, manager, a.ID, session.StatusRunning, 5*time.Second); status != session.StatusRunning {
		t.Fatalf("A status = %s, want running", status)
	}

	b := saveWaitingQueueSession(t, manager, projectID, "work-B")
	server.publishSessionEvent(a.ID, runtimeToolStarted("a-tool", "Bash", `{"command":"go test"}`))
	awaitActivityCondition(t, 5*time.Second, "A waits", func() bool {
		return server.activity().waitingPayload(a.ID) != nil
	})
	if got := gate.awaitStarted(t, 5*time.Second); got != "work-B" {
		t.Fatalf("started while A waits = %q, want work-B", got)
	}
	if status := waitSessionStatus(t, manager, b.ID, session.StatusRunning, 5*time.Second); status != session.StatusRunning {
		t.Fatalf("B status = %s, want running", status)
	}

	server.publishSessionEvent(a.ID, ChatStreamEvent{Type: "assistant_delta", TurnID: "turn-A", Delta: "continuing"})
	server.publishSessionEvent(a.ID, runtimeToolCompleted("a-tool", "Bash"))
	awaitActivityCondition(t, 2*time.Second, "A returns", func() bool {
		return server.activity().waitingPayload(a.ID) == nil
	})
	usage := server.currentConcurrencyUsage()
	if usage.Running != 2 || usage.Waiting != 0 {
		t.Fatalf("usage after A returns = running %d waiting %d, want 2/0", usage.Running, usage.Waiting)
	}

	c := saveWaitingQueueSession(t, manager, projectID, "work-C")
	if server.reserveSessionSlot(c) {
		server.releaseSessionSlot(c.ID)
		t.Fatal("C was admitted past the limit after A returned")
	}
	server.triggerSerialSessionQueue(projectID)
	assertActivityConditionStaysFalse(t, 400*time.Millisecond, "C started after A returned", func() bool {
		select {
		case marker := <-gate.started:
			t.Fatalf("C started unexpectedly: %s", marker)
			return true
		default:
		}
		loaded, err := manager.Get(c.ID)
		return err == nil && loaded.Status != session.StatusQueued
	})
}

func TestSurplusQueueWorkersRetireAfterWaitingSessionReturns(t *testing.T) {
	t.Setenv("A2GENT_PARENT_PROXY_URL", "")
	t.Setenv("OPENAI_BASE_URL", "")
	gate := newQueueTestGate("work-A", "work-B", "work-C")
	server, manager, projectID := newQueueProjectServerWithProvider(t, nil, gate.handler())
	t.Cleanup(gate.releaseAll)
	server.activity().delay = activityTestDelay
	setConcurrencyWithoutResume(t, server, concurrencyConfig{ProjectLimits: map[string]int{projectID: 2}})

	a := saveWaitingQueueSession(t, manager, projectID, "work-A")
	b := saveWaitingQueueSession(t, manager, projectID, "work-B")
	server.triggerSerialSessionQueue(projectID)
	started := map[string]bool{
		gate.awaitStarted(t, 5*time.Second): true,
		gate.awaitStarted(t, 5*time.Second): true,
	}
	if !started["work-A"] || !started["work-B"] {
		t.Fatalf("initial started = %v, want work-A and work-B", started)
	}
	waitSessionStatus(t, manager, a.ID, session.StatusRunning, 5*time.Second)
	waitSessionStatus(t, manager, b.ID, session.StatusRunning, 5*time.Second)

	c := saveWaitingQueueSession(t, manager, projectID, "work-C")
	server.publishSessionEvent(a.ID, runtimeToolStarted("a-tool", "Bash", `{"command":"go test"}`))
	awaitActivityCondition(t, 5*time.Second, "A waits", func() bool {
		return server.activity().waitingPayload(a.ID) != nil
	})
	if got := gate.awaitStarted(t, 5*time.Second); got != "work-C" {
		t.Fatalf("started while A waits = %q, want work-C", got)
	}
	waitSessionStatus(t, manager, c.ID, session.StatusRunning, 5*time.Second)
	awaitActivityCondition(t, 2*time.Second, "three workers spawned", func() bool {
		return serialQueueWorkerCount(server, projectID) == 3
	})

	gate.release("work-A")
	if status := waitSessionStatus(t, manager, a.ID, session.StatusCompleted, 5*time.Second); status != session.StatusCompleted {
		t.Fatalf("A status = %s, want completed", status)
	}
	awaitActivityCondition(t, 5*time.Second, "surplus worker retired", func() bool {
		return serialQueueWorkerCount(server, projectID) == 2
	})
}
