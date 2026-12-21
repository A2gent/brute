package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/storage"
)

// A job deferred for quota must run exactly once after the reset, not once per missed tick.
func TestQuotaDeferredJobRunsOnceAfterReset(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	start := time.Now().Add(-6 * time.Hour).Truncate(time.Minute)
	job := &storage.RecurringJob{
		ID: "job-quota", Name: "every 5 min", ScheduleCron: "*/5 * * * *", TaskPrompt: "x", TaskPromptSource: "text",
		Enabled: true, LastRunAt: &start, NextRunAt: &start, CreatedAt: start, UpdatedAt: start,
	}
	if err := store.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	s := NewScheduler(store, nil, nil, nil, nil)
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	runs := 0
	s.SetJobExecutor(func(_ context.Context, j *storage.RecurringJob) {
		if j.QuotaWaitUntil == nil {
			j.QuotaWaitUntil, j.QuotaWaitProvider = &reset, "anthropic"
			return
		}
		runs++
	})

	s.checkAndRunDueJobs(context.Background())
	s.wg.Wait()
	deferred, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deferred.NextRunAt == nil || !deferred.NextRunAt.Equal(reset) || deferred.QuotaWaitUntil == nil || deferred.QuotaWaitProvider != "anthropic" {
		t.Fatalf("deferred job = next %v wait %v %q, want next run at reset %v", deferred.NextRunAt, deferred.QuotaWaitUntil, deferred.QuotaWaitProvider, reset)
	}
	if deferred.LastRunAt == nil || !deferred.LastRunAt.Equal(start) {
		t.Fatalf("deferral changed last run: %v, want %v", deferred.LastRunAt, start)
	}

	// The reset has passed: simulate the tick at reset time with the job as stored.
	past := time.Now().Add(-time.Second)
	deferred.QuotaWaitUntil, deferred.NextRunAt = &past, &past
	if _, err := store.UpdateExistingJob(deferred); err != nil {
		t.Fatal(err)
	}
	s.checkAndRunDueJobs(context.Background())
	s.wg.Wait()
	s.checkAndRunDueJobs(context.Background())
	s.wg.Wait()
	if runs != 1 {
		t.Fatalf("runs after reset = %d, want exactly 1", runs)
	}
	ran, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ran.QuotaWaitUntil != nil || ran.QuotaWaitProvider != "" {
		t.Fatalf("quota wait not cleared after run: %v %q", ran.QuotaWaitUntil, ran.QuotaWaitProvider)
	}
	if ran.NextRunAt == nil || !ran.NextRunAt.After(time.Now()) || ran.NextRunAt.Sub(time.Now()) > 5*time.Minute {
		t.Fatalf("next run = %v, want the next cron tick after the attempt", ran.NextRunAt)
	}
}
