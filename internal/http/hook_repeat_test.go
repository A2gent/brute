package http

import (
	"testing"

	"github.com/A2gent/brute/internal/hooks"
	"github.com/A2gent/brute/internal/storage"
)

func TestHookMayRepeat(t *testing.T) {
	job := &storage.RecurringJob{ID: "hook", TriggerSource: hooks.SourceAgent, TriggerRepeatDelay: 30}
	own := hooks.Event{Type: hooks.TypeSessionCompleted, JobID: "hook", Chain: []string{"hook"}}

	if !hookMayRepeat(job, own) {
		t.Fatal("a hook must repeat after its own session finishes")
	}
	if hookMayRepeat(job, hooks.Event{JobID: "other", Chain: []string{"hook"}}) {
		t.Fatal("a session started by another hook must not repeat this hook")
	}
	for _, eventType := range []string{hooks.TypeSessionInputRequired, hooks.TypeSessionFailed} {
		if hookMayRepeat(job, hooks.Event{Type: eventType, JobID: "hook", Chain: []string{"hook"}}) {
			t.Fatalf("hook must not repeat on %s", eventType)
		}
	}
	job.TriggerRepeatDelay = 0
	if hookMayRepeat(job, own) {
		t.Fatal("repeat must stay off without a delay")
	}
	job.TriggerRepeatDelay = 30
	capped := hooks.Event{Type: hooks.TypeSessionCompleted, JobID: "hook"}
	for range hookRepeatMaxRuns {
		capped.Chain = append(capped.Chain, "hook")
	}
	if hookMayRepeat(job, capped) {
		t.Fatal("repeat must stop at the run cap")
	}
}
