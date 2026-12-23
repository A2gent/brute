package storage

import (
	"testing"
	"time"
)

func TestJobIgnoreResourceLimitsSurvivesGetDueJobs(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	job := &RecurringJob{ID: "due-ignore-limits", Name: "Cleanup", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "clean", QueueSerial: true, IgnoreResourceLimits: true, Enabled: true, NextRunAt: &due, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}
	dueJobs, err := store.GetDueJobs(now)
	if err != nil {
		t.Fatalf("GetDueJobs: %v", err)
	}
	for _, candidate := range dueJobs {
		if candidate.ID == job.ID {
			if !candidate.IgnoreResourceLimits {
				t.Fatal("GetDueJobs lost IgnoreResourceLimits")
			}
			return
		}
	}
	t.Fatal("job missing from GetDueJobs")
}

func TestJobIgnoreResourceLimitsMigrationDefaultsOffOnOldDatabase(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSQLiteStore(dir)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	now := time.Now().UTC()
	job := &RecurringJob{ID: "pre-column-job", Name: "Old", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "clean", QueueSerial: true, IgnoreResourceLimits: true, Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}
	if _, err := store.db.Exec(`ALTER TABLE recurring_jobs DROP COLUMN ignore_resource_limits`); err != nil {
		t.Fatalf("drop column to simulate an older database: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for open := 1; open <= 2; open++ {
		store, err = NewSQLiteStore(dir)
		if err != nil {
			t.Fatalf("open %d: %v", open, err)
		}
		stored, err := store.GetJob(job.ID)
		if err != nil {
			t.Fatalf("open %d GetJob: %v", open, err)
		}
		if stored.IgnoreResourceLimits {
			t.Fatalf("open %d: job from a database without the column defaulted to exempt", open)
		}
		exists, err := store.columnExists("recurring_jobs", "ignore_resource_limits")
		if err != nil || !exists {
			t.Fatalf("open %d: column after migration exists=%v err=%v", open, exists, err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("open %d Close: %v", open, err)
		}
	}
}
