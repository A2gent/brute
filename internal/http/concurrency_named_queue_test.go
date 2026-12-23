package http

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func setConcurrencyWithoutResume(t *testing.T, server *Server, cfg concurrencyConfig) {
	t.Helper()
	encoded, err := encodeConcurrencyConfig(cfg)
	if err != nil {
		t.Fatalf("encode concurrency: %v", err)
	}
	if err := server.saveSingleSetting(concurrencySettingKey, encoded); err != nil {
		t.Fatalf("save concurrency: %v", err)
	}
	server.invalidateConcurrencyConfig()
}

func claimNext(t *testing.T, server *Server, scope string) string {
	t.Helper()
	next, err := server.nextSerialQueuedSession(scope)
	if err != nil {
		t.Fatalf("next session of %s: %v", scope, err)
	}
	if next == nil {
		return ""
	}
	return next.ID
}

func TestNamedQueueIsNotCountedAgainstProjectLimit(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		ProjectLimits: map[string]int{projectID: 1},
		Queues:        []sessionQueueConfig{{Name: "director", Limit: 1}},
	})
	director := newProjectSession(t, manager, projectID, "")
	setSessionQueueName(director, "director")
	secondDirector := newProjectSession(t, manager, projectID, "")
	setSessionQueueName(secondDirector, "director")
	first := newProjectSession(t, manager, projectID, "")
	second := newProjectSession(t, manager, projectID, "")

	if !server.reserveSessionSlot(director) {
		t.Fatal("named queue session was not admitted")
	}
	if !server.reserveSessionSlot(first) {
		t.Fatal("named queue session took the project slot")
	}
	if server.reserveSessionSlot(second) {
		t.Fatal("default queue session admitted past the project limit")
	}
	if server.reserveSessionSlot(secondDirector) {
		t.Fatal("named queue session admitted past its own queue limit")
	}
	usage := server.currentConcurrencyUsage()
	if usage.Running != 2 || usage.Projects[projectID] != 1 || usage.Queues["director"] != 1 {
		t.Fatalf("usage = %+v, want 2 running, 1 in project, 1 in director", usage)
	}
	server.releaseSessionSlot(director.ID)
	if !server.reserveSessionSlot(secondDirector) {
		t.Fatal("named queue session was blocked by the full project")
	}
}

func TestNamedQueueRespectsGlobalLimit(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		MaxSessions: 1,
		Queues:      []sessionQueueConfig{{Name: "director", Limit: 5}},
	})
	director := newProjectSession(t, manager, projectID, "")
	setSessionQueueName(director, "director")
	if !server.reserveSessionSlot(newProjectSession(t, manager, projectID, "")) {
		t.Fatal("first session was not admitted")
	}
	if server.reserveSessionSlot(director) {
		t.Fatal("named queue session admitted past the global limit")
	}
}

func TestDefaultBacklogLeavesGlobalSlotToNamedQueue(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		MaxSessions:   2,
		ProjectLimits: map[string]int{projectID: 5},
		Queues:        []sessionQueueConfig{{Name: "director", Limit: 1}},
	})
	oldest := saveNamedQueueSession(t, manager, projectID, "")
	saveNamedQueueSession(t, manager, projectID, "")
	director := saveNamedQueueSession(t, manager, projectID, "director")
	saveNamedQueueSession(t, manager, projectID, "director")

	if got := claimNext(t, server, projectID); got != oldest.ID {
		t.Fatalf("first default claim = %q, want the oldest session %q", got, oldest.ID)
	}
	if got := claimNext(t, server, projectID); got != "" {
		t.Fatalf("default backlog claimed %q, the last slot belongs to the named queue", got)
	}
	if server.hasUnclaimedSerialQueuedSession(projectID) {
		t.Fatal("default backlog reported as startable while it yields to the named queue")
	}
	if got := claimNext(t, server, serialQueueScope(projectID, "director")); got != director.ID {
		t.Fatalf("named queue claim = %q, want %q", got, director.ID)
	}
}

func TestDefaultBacklogUsesSlotNamedQueueCannotTake(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		MaxSessions: 2,
		Queues:      []sessionQueueConfig{{Name: "director", Limit: 1}},
	})
	backlog := saveNamedQueueSession(t, manager, projectID, "")
	director := saveNamedQueueSession(t, manager, projectID, "director")
	saveNamedQueueSession(t, manager, projectID, "director")

	if got := claimNext(t, server, serialQueueScope(projectID, "director")); got != director.ID {
		t.Fatalf("named queue claim = %q, want %q", got, director.ID)
	}
	if got := claimNext(t, server, projectID); got != backlog.ID {
		t.Fatalf("default claim = %q, want %q: a full named queue must not hold the free slot", got, backlog.ID)
	}
}

func TestSessionAwaitingAdmissionStaysInItsNamedQueue(t *testing.T) {
	projectID := "project"
	sess := &session.Session{ProjectID: &projectID, Metadata: map[string]interface{}{sessionAwaitsAdmissionKey: true}}
	if got := serialQueueScopeForSession(sess); got != serialQueueAdmissionScope {
		t.Fatalf("default scope = %q, want %q", got, serialQueueAdmissionScope)
	}
	setSessionQueueName(sess, "director")
	if got := serialQueueScopeForSession(sess); got != "project/director" {
		t.Fatalf("named scope = %q, want project/director", got)
	}
	sess.ProjectID = nil
	if got := serialQueueScopeForSession(sess); got != serialQueueAdmissionScope {
		t.Fatalf("scope without project = %q, want %q", got, serialQueueAdmissionScope)
	}
}

func newGatedQueueServer(t *testing.T) (*Server, *session.Manager, string, chan string, chan struct{}) {
	t.Helper()
	started := make(chan string, 16)
	proceed := make(chan struct{}, 16)
	server, manager, projectID := newQueueProjectServerWithProvider(t, nil, func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "director work") {
			started <- "director"
		} else {
			started <- "default"
		}
		<-proceed
	})
	t.Cleanup(func() { close(proceed) })
	return server, manager, projectID, started, proceed
}

func awaitStarted(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case name := <-started:
		return name
	case <-time.After(5 * time.Second):
		t.Fatal("no session started")
		return ""
	}
}

func startDirectorLoop(t *testing.T, server *Server, projectID string) string {
	t.Helper()
	job := &storage.RecurringJob{
		ID: "director-loop", ProjectID: &projectID, Name: "Director", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "director work", QueueSerial: true, QueueName: "director", Enabled: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := server.store.SaveJob(job); err != nil {
		t.Fatalf("save job: %v", err)
	}
	exec, err := server.StartJobExecutionAsync(job)
	if err != nil {
		t.Fatalf("start loop: %v", err)
	}
	if exec.SessionID == "" {
		t.Fatalf("loop was not launched: %+v", exec)
	}
	return exec.SessionID
}

func TestDirectorLoopStartsWhileProjectIsFull(t *testing.T) {
	server, manager, projectID, started, _ := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		ProjectLimits: map[string]int{projectID: 1},
		Queues:        []sessionQueueConfig{{Name: "director", Limit: 1}},
	})
	saveNamedQueueSession(t, manager, projectID, "")
	saveNamedQueueSession(t, manager, projectID, "")
	server.triggerSerialSessionQueue(projectID)
	if got := awaitStarted(t, started); got != "default" {
		t.Fatalf("first run = %s, want default", got)
	}
	startDirectorLoop(t, server, projectID)
	if got := awaitStarted(t, started); got != "director" {
		t.Fatalf("second run = %s, want director", got)
	}
	select {
	case got := <-started:
		t.Fatalf("%s run started past the project and queue limits", got)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestDirectorLoopOvertakesDefaultBacklogUnderGlobalLimit(t *testing.T) {
	server, manager, projectID, started, proceed := newGatedQueueServer(t)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		MaxSessions: 1,
		Queues:      []sessionQueueConfig{{Name: "director", Limit: 1}},
	})
	backlog := []*session.Session{
		saveNamedQueueSession(t, manager, projectID, ""),
		saveNamedQueueSession(t, manager, projectID, ""),
		saveNamedQueueSession(t, manager, projectID, ""),
	}
	server.triggerSerialSessionQueue(projectID)
	if got := awaitStarted(t, started); got != "default" {
		t.Fatalf("first run = %s, want default", got)
	}
	directorID := startDirectorLoop(t, server, projectID)

	order := make([]string, 0, 3)
	for range 3 {
		proceed <- struct{}{}
		order = append(order, awaitStarted(t, started))
	}
	proceed <- struct{}{}
	if got := strings.Join(order, ","); got != "director,default,default" {
		t.Fatalf("runs after the first = %s, want director,default,default", got)
	}
	for _, id := range []string{directorID, backlog[0].ID, backlog[1].ID, backlog[2].ID} {
		if got := waitSessionStatus(t, manager, id, session.StatusCompleted, 5*time.Second); got != session.StatusCompleted {
			t.Fatalf("session %s status = %s, want completed", id, got)
		}
	}
}
