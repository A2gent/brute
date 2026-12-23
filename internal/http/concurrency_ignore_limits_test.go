package http

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/session"
)

func TestExemptSessionNotBlockedByQueuedSessionThatLoadHoldsBack(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		MaxSessions:   1,
		MaxCPUPercent: 80,
		Queues:        []sessionQueueConfig{{Name: "browser", Limit: 1}},
	})
	setCPULoad(t, server, 95)
	saveNamedQueueSession(t, manager, projectID, "browser")
	exempt := newProjectSession(t, manager, projectID, "")
	exempt.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true

	queued, err := server.runnableQueuedSessions()
	if err != nil {
		t.Fatalf("list queued sessions: %v", err)
	}
	if !server.reserveQueuedSessionSlot(exempt, queued) {
		t.Fatal("exempt session was refused for a global slot that nothing holds: the queued browser session load holds back is counted as running")
	}
}

func TestQueuedNamedSessionHoldsGlobalSlotAgainstCandidates(t *testing.T) {
	cases := []struct {
		name            string
		load            bool
		namedExempt     bool
		candidateExempt bool
	}{
		{"no load, normal candidate", false, false, false},
		{"load, exempt named and exempt candidate", true, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, manager, projectID := newNamedQueueProjectServer(t, nil)
			cfg := concurrencyConfig{MaxSessions: 1, Queues: []sessionQueueConfig{{Name: "browser", Limit: 1}}}
			if tc.load {
				cfg.MaxCPUPercent = 80
			}
			setConcurrencyWithoutResume(t, server, cfg)
			if tc.load {
				setCPULoad(t, server, 95)
			}
			named := saveNamedQueueSession(t, manager, projectID, "browser")
			if tc.namedExempt {
				named.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
				if err := manager.Save(named); err != nil {
					t.Fatalf("save exempt named session: %v", err)
				}
			}
			queued, err := server.runnableQueuedSessions()
			if err != nil {
				t.Fatalf("list queued sessions: %v", err)
			}
			candidate := newProjectSession(t, manager, projectID, "")
			if tc.candidateExempt {
				candidate.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
			}
			if server.reserveQueuedSessionSlot(candidate, queued) {
				t.Fatal("candidate was admitted while a queued named-queue session will take the only global slot")
			}
		})
	}
}

func setResourceSample(t *testing.T, server *Server, reading resourceReading) {
	t.Helper()
	st := server.concurrencyState()
	st.sampleMu.Lock()
	defer st.sampleMu.Unlock()
	st.sample = &reading
}

func TestIgnoreResourceLimitsLiftsRAMAndGPUBlocks(t *testing.T) {
	gpu := 95.0
	cases := []struct {
		name    string
		cfg     concurrencyConfig
		reading resourceReading
	}{
		{"RAM", concurrencyConfig{MaxRAMPercent: 90}, resourceReading{RAMPercent: 95}},
		{"GPU", concurrencyConfig{MaxGPUPercent: 80}, resourceReading{GPUPercent: &gpu, GPUAvailable: true}},
	}
	for _, tc := range cases {
		for _, ignore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s ignore=%v", tc.name, ignore), func(t *testing.T) {
				server, manager, projectID := newNamedQueueProjectServer(t, nil)
				setConcurrencyWithoutResume(t, server, tc.cfg)
				setResourceSample(t, server, tc.reading)
				sess := newProjectSession(t, manager, projectID, "")
				if ignore {
					sess.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
				}
				if got := server.reserveSessionSlot(sess); got != ignore {
					t.Fatalf("admitted = %v, want %v", got, ignore)
				}
			})
		}
	}
}

func TestExemptSessionsStartingTogetherNeverExceedGlobalLimit(t *testing.T) {
	const limit = 2
	const candidates = 8
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{MaxSessions: limit, MaxCPUPercent: 80})
	setCPULoad(t, server, 95)
	sessions := make([]*session.Session, 0, candidates)
	for range candidates {
		sess := newProjectSession(t, manager, projectID, "")
		sess.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
		sessions = append(sessions, sess)
	}

	var admitted atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, sess := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if server.reserveSessionSlot(sess) {
				admitted.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := admitted.Load(); got != limit {
		t.Fatalf("admitted = %d exempt sessions at once, want %d", got, limit)
	}
}

func TestExemptNamedQueueSessionReservesItsGlobalSlot(t *testing.T) {
	server, manager, projectID := newNamedQueueProjectServer(t, nil)
	setConcurrencyWithoutResume(t, server, concurrencyConfig{
		MaxSessions:   1,
		MaxCPUPercent: 80,
		Queues:        []sessionQueueConfig{{Name: "browser", Limit: 1}},
	})
	setCPULoad(t, server, 95)
	exempt := newProjectSession(t, manager, projectID, "")
	setSessionQueueName(exempt, "browser")
	exempt.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
	if !server.reserveSessionSlot(exempt) {
		t.Fatal("exempt named-queue session was not admitted under load")
	}
	candidate := newProjectSession(t, manager, projectID, "")
	candidate.Metadata[jobs.SessionIgnoreResourceLimitsKey] = true
	if server.reserveSessionSlot(candidate) {
		t.Fatal("admitted a second session while the exempt named-queue session holds the only global slot")
	}
}
