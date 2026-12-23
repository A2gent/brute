package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func saveResourceLimitLoop(t *testing.T, server *Server, projectID string, queueSerial, ignore bool) *storage.RecurringJob {
	t.Helper()
	job := &storage.RecurringJob{
		ID: "cleanup-loop", ProjectID: &projectID, Name: "Cleanup", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "cleanup work", QueueSerial: queueSerial, IgnoreResourceLimits: ignore,
		Enabled: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := server.store.SaveJob(job); err != nil {
		t.Fatalf("save job: %v", err)
	}
	return job
}

func TestLoopIgnoreResourceLimitsStartsOnlyWhenOptedIn(t *testing.T) {
	cases := []struct {
		name        string
		queueSerial bool
		ignore      bool
		wantStart   bool
	}{
		{"serial queue opted in starts under CPU load", true, true, true},
		{"serial queue without the option stays queued", true, false, false},
		{"direct start opted in starts under CPU load", false, true, true},
		{"direct start without the option stays queued", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, manager, projectID, started, _ := newGatedQueueServer(t)
			setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxCPUPercent: 80})
			setCPULoad(t, server, 95)
			job := saveResourceLimitLoop(t, server, projectID, tc.queueSerial, tc.ignore)

			exec, err := server.StartJobExecutionAsync(job)
			if err != nil {
				t.Fatalf("start loop: %v", err)
			}
			if exec.SessionID == "" {
				t.Fatalf("loop was not launched: %+v", exec)
			}

			if !tc.wantStart {
				if got := waitSessionStatus(t, manager, exec.SessionID, session.StatusCompleted, 300*time.Millisecond); got != session.StatusQueued {
					t.Fatalf("status under CPU load = %s, want queued", got)
				}
				select {
				case <-started:
					t.Fatal("loop without ignore_resource_limits ran under CPU load")
				case <-time.After(100 * time.Millisecond):
				}
				return
			}

			if got := waitSessionStatus(t, manager, exec.SessionID, session.StatusRunning, 5*time.Second); got != session.StatusRunning {
				t.Fatalf("status = %s, want running", got)
			}
			if got := awaitStarted(t, started); got != "default" {
				t.Fatalf("started run = %s, want default", got)
			}
			reloaded, err := manager.Get(exec.SessionID)
			if err != nil {
				t.Fatalf("reload session: %v", err)
			}
			if _, ok := reloaded.Metadata[jobs.SessionIgnoreResourceLimitsKey]; ok {
				t.Fatal("running session kept ignore_resource_limits")
			}
			if sessionIgnoresResourceLimits(reloaded) {
				t.Fatal("running session still exempt from resource limits")
			}
		})
	}
}

func TestLoopIgnoreResourceLimitsKeepsSessionLimit(t *testing.T) {
	for _, queueSerial := range []bool{true, false} {
		name := "direct start"
		if queueSerial {
			name = "serial queue"
		}
		t.Run(name, func(t *testing.T) {
			server, manager, projectID, started, _ := newGatedQueueServer(t)
			setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxSessions: 1})
			holder := newProjectSession(t, manager, projectID, "")
			if !server.reserveSessionSlot(holder) {
				t.Fatal("holder session was not admitted")
			}
			setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxSessions: 1, MaxCPUPercent: 80})
			setCPULoad(t, server, 95)
			job := saveResourceLimitLoop(t, server, projectID, queueSerial, true)

			exec, err := server.StartJobExecutionAsync(job)
			if err != nil {
				t.Fatalf("start loop: %v", err)
			}
			if got := waitSessionStatus(t, manager, exec.SessionID, session.StatusCompleted, 300*time.Millisecond); got != session.StatusQueued {
				t.Fatalf("status with the global limit full = %s, want queued", got)
			}

			server.releaseSessionSlot(holder.ID)
			if got := awaitStarted(t, started); got != "default" {
				t.Fatalf("started run = %s, want default", got)
			}
		})
	}
}

func TestCreateSessionCannotGrantResourceLimitExemption(t *testing.T) {
	server, manager, _ := newNamedQueueProjectServer(t, nil)
	body, err := json.Marshal(CreateSessionRequest{
		AgentID:  "build",
		Metadata: map[string]interface{}{jobs.SessionIgnoreResourceLimitsKey: true},
	})
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	rec := httptest.NewRecorder()
	server.handleCreateSession(rec, httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created CreateSessionResponse
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	sess, err := manager.Get(created.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if _, ok := sess.Metadata[jobs.SessionIgnoreResourceLimitsKey]; ok {
		t.Fatal("session create API stored ignore_resource_limits from request metadata")
	}
}

func TestExemptDirectorLoopOvertakesASessionThatLoadHoldsBack(t *testing.T) {
	cases := []struct {
		name       string
		globalFull bool
		want       session.Status
	}{
		{"free global slot", false, session.StatusRunning},
		{"global limit reached", true, session.StatusQueued},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, manager, projectID, _, _ := newGatedQueueServer(t)
			setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxSessions: 1})
			if tc.globalFull && !server.reserveSessionSlot(newProjectSession(t, manager, projectID, "")) {
				t.Fatal("holder session was not admitted")
			}
			setConcurrencyWithoutResume(t, server, concurrencyConfig{
				MaxSessions: 1, MaxCPUPercent: 80, Queues: []sessionQueueConfig{{Name: "director", Limit: 1}},
			})
			setCPULoad(t, server, 95)
			heldBack := startDirectorLoop(t, server, projectID)
			sweep := saveResourceLimitLoop(t, server, projectID, true, true)
			sweep.QueueName = "director"
			if err := server.store.SaveJob(sweep); err != nil {
				t.Fatalf("save job: %v", err)
			}
			exec, err := server.StartJobExecutionAsync(sweep)
			if err != nil {
				t.Fatalf("start loop: %v", err)
			}
			wait := 5 * time.Second
			if tc.globalFull {
				wait = 300 * time.Millisecond
			}
			if got := waitSessionStatus(t, manager, exec.SessionID, session.StatusRunning, wait); got != tc.want {
				t.Fatalf("exempt loop = %s, want %s", got, tc.want)
			}
			if got := waitSessionStatus(t, manager, heldBack, session.StatusRunning, 200*time.Millisecond); got != session.StatusQueued {
				t.Fatalf("loop held back by load = %s, want queued", got)
			}
		})
	}
}
