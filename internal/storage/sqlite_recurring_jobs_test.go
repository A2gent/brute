package storage

import (
	"testing"
	"time"
)

func TestProjectRecurringJobPersistenceAndDelete(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	projectID := "project-recurring-job-test"
	projectFolder := t.TempDir()
	project := &Project{
		ID:        projectID,
		Name:      "Recurring Job Test",
		Folder:    &projectFolder,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.SaveProject(project); err != nil {
		t.Fatalf("SaveProject: %v", err)
	}

	nextRun := now.Add(-time.Minute)
	job := &RecurringJob{
		ID:               "job-project-scoped",
		ProjectID:        &projectID,
		Name:             "Project scoped job",
		ScheduleHuman:    "every hour",
		ScheduleCron:     "0 * * * *",
		TaskPrompt:       "Do the project thing",
		TaskPromptSource: "text",
		Enabled:          true,
		NextRunAt:        &nextRun,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}

	got, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if got.ProjectID == nil || *got.ProjectID != projectID {
		t.Fatalf("GetJob ProjectID = %v, want %q", got.ProjectID, projectID)
	}

	due, err := store.GetDueJobs(now)
	if err != nil {
		t.Fatalf("GetDueJobs: %v", err)
	}
	if len(due) != 1 || due[0].ProjectID == nil || *due[0].ProjectID != projectID {
		t.Fatalf("GetDueJobs project IDs = %#v, want one job in %q", due, projectID)
	}

	if err := store.SaveJobExecution(&JobExecution{
		ID:        "exec-project-scoped",
		JobID:     job.ID,
		Status:    "success",
		StartedAt: now,
	}); err != nil {
		t.Fatalf("SaveJobExecution: %v", err)
	}

	if err := store.DeleteProject(projectID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := store.GetJob(job.ID); err == nil {
		t.Fatal("GetJob after DeleteProject succeeded, want not found")
	}
	executions, err := store.ListJobExecutions(job.ID, 10)
	if err != nil {
		t.Fatalf("ListJobExecutions after DeleteProject: %v", err)
	}
	if len(executions) != 0 {
		t.Fatalf("ListJobExecutions after DeleteProject returned %d executions, want 0", len(executions))
	}
}

func TestUpdateExistingJobDoesNotResurrectDeletedJob(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	job := &RecurringJob{
		ID:               "job-delete-while-running",
		Name:             "task, micro",
		ScheduleHuman:    "every 20 min",
		ScheduleCron:     "*/20 * * * *",
		TaskPrompt:       "Do a light TODO item",
		TaskPromptSource: "text",
		Enabled:          true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}
	if err := store.DeleteJob(job.ID); err != nil {
		t.Fatalf("DeleteJob: %v", err)
	}

	// Reproduce the bug path: in-memory job still held by a finishing run.
	nextRun := now.Add(20 * time.Minute)
	job.LastRunAt = &now
	job.NextRunAt = &nextRun
	job.UpdatedAt = now.Add(time.Minute)

	updated, err := store.UpdateExistingJob(job)
	if err != nil {
		t.Fatalf("UpdateExistingJob: %v", err)
	}
	if updated {
		t.Fatal("UpdateExistingJob reported updated=true for deleted job")
	}
	if _, err := store.GetJob(job.ID); err == nil {
		t.Fatal("GetJob succeeded after UpdateExistingJob on deleted job; loop was resurrected")
	}

	// Contrast: SaveJob would insert the deleted row again (the old bug).
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob after delete: %v", err)
	}
	if _, err := store.GetJob(job.ID); err != nil {
		t.Fatalf("expected SaveJob to resurrect deleted job for contrast, got: %v", err)
	}
}

func TestUpdateExistingJobUpdatesScheduleWhenPresent(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	job := &RecurringJob{
		ID:               "job-update-existing",
		Name:             "keep me",
		ScheduleHuman:    "every hour",
		ScheduleCron:     "0 * * * *",
		TaskPrompt:       "work",
		TaskPromptSource: "text",
		Enabled:          true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}

	nextRun := now.Add(time.Hour)
	job.LastRunAt = &now
	job.NextRunAt = &nextRun
	job.UpdatedAt = now.Add(time.Second)
	updated, err := store.UpdateExistingJob(job)
	if err != nil {
		t.Fatalf("UpdateExistingJob: %v", err)
	}
	if !updated {
		t.Fatal("UpdateExistingJob reported updated=false for existing job")
	}

	got, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if got.LastRunAt == nil || got.NextRunAt == nil {
		t.Fatalf("expected last/next run to be set, got %#v", got)
	}
}

func TestUpdateExistingJobKeepsConcurrentUserEdits(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	job := &RecurringJob{
		ID:               "job-disabled-mid-run",
		Name:             "task, micro",
		ScheduleHuman:    "every 20 min",
		ScheduleCron:     "*/20 * * * *",
		TaskPrompt:       "Do a light TODO item",
		TaskPromptSource: "text",
		Enabled:          true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}

	// A run started with this snapshot (Enabled=true). Meanwhile the user disables and
	// renames the loop in the UI, which SaveJob persists as an independent write.
	edited := *job
	edited.Enabled = false
	edited.Name = "task, micro (paused)"
	if err := store.SaveJob(&edited); err != nil {
		t.Fatalf("SaveJob edit: %v", err)
	}

	// The finishing run reschedules using its now-stale snapshot (still Enabled=true).
	nextRun := now.Add(20 * time.Minute)
	job.LastRunAt = &now
	job.NextRunAt = &nextRun
	job.UpdatedAt = now.Add(time.Minute)
	updated, err := store.UpdateExistingJob(job)
	if err != nil {
		t.Fatalf("UpdateExistingJob: %v", err)
	}
	if !updated {
		t.Fatal("UpdateExistingJob reported updated=false for existing job")
	}

	got, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if got.Enabled {
		t.Fatal("reschedule re-enabled a loop the user disabled mid-run")
	}
	if got.Name != "task, micro (paused)" {
		t.Fatalf("reschedule reverted user rename: got %q", got.Name)
	}
	if got.LastRunAt == nil || got.NextRunAt == nil {
		t.Fatalf("expected scheduling fields to be set, got %#v", got)
	}
}

func TestSaveJobExecutionUpdatesSessionID(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	job := &RecurringJob{
		ID:               "job-exec-session-link",
		Name:             "Execution session link",
		ScheduleHuman:    "every hour",
		ScheduleCron:     "0 * * * *",
		TaskPrompt:       "Do the thing",
		TaskPromptSource: "text",
		Enabled:          true,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}

	exec := &JobExecution{
		ID:        "exec-link",
		JobID:     job.ID,
		Status:    "running",
		StartedAt: now,
	}
	if err := store.SaveJobExecution(exec); err != nil {
		t.Fatalf("SaveJobExecution initial: %v", err)
	}

	exec.SessionID = "session-created-after-exec"
	exec.Status = "failed"
	finishedAt := now.Add(time.Second)
	exec.FinishedAt = &finishedAt
	exec.Error = "provider unavailable"
	if err := store.SaveJobExecution(exec); err != nil {
		t.Fatalf("SaveJobExecution update: %v", err)
	}

	got, err := store.GetJobExecution(exec.ID)
	if err != nil {
		t.Fatalf("GetJobExecution: %v", err)
	}
	if got.SessionID != exec.SessionID {
		t.Fatalf("SessionID = %q, want %q", got.SessionID, exec.SessionID)
	}
	if got.Status != "failed" || got.Error != exec.Error || got.FinishedAt == nil {
		t.Fatalf("updated execution = %#v, want failed with error and finished_at", got)
	}
}

func TestListSessionsIncludesRecurringJobSessions(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	jobID := "job-visible-in-session-list"
	regularSession := &Session{
		ID:        "regular-session",
		AgentID:   "build",
		Title:     "Regular session",
		Status:    "completed",
		Metadata:  map[string]interface{}{},
		CreatedAt: now.Add(-time.Minute),
		UpdatedAt: now.Add(-time.Minute),
	}
	jobSession := &Session{
		ID:        "job-session",
		AgentID:   "build",
		JobID:     &jobID,
		Title:     "Scheduled session",
		Status:    "completed",
		Metadata:  map[string]interface{}{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.SaveSession(regularSession); err != nil {
		t.Fatalf("SaveSession regular: %v", err)
	}
	if err := store.SaveSession(jobSession); err != nil {
		t.Fatalf("SaveSession job: %v", err)
	}

	sessions, err := store.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("ListSessions returned %d sessions, want 2", len(sessions))
	}

	byID := map[string]*Session{}
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	if byID[regularSession.ID] == nil {
		t.Fatalf("ListSessions missing regular session %q", regularSession.ID)
	}
	listedJobSession := byID[jobSession.ID]
	if listedJobSession == nil {
		t.Fatalf("ListSessions missing recurring job session %q", jobSession.ID)
	}
	if listedJobSession.JobID == nil || *listedJobSession.JobID != jobID {
		t.Fatalf("ListSessions job_id = %v, want %q", listedJobSession.JobID, jobID)
	}
}

func TestJobQueueNamePersistenceAndDetach(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	projectID := "project-job-queue-name"
	if err := store.SaveProject(&Project{ID: projectID, Name: "Queues", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("SaveProject: %v", err)
	}

	keep := &RecurringJob{ID: "job-keep", ProjectID: &projectID, Name: "Keep", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "work", QueueSerial: true, QueueName: "godot", Enabled: true, CreatedAt: now, UpdatedAt: now}
	drop := &RecurringJob{ID: "job-drop", ProjectID: &projectID, Name: "Drop", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "work", QueueSerial: true, QueueName: "images", Enabled: true, CreatedAt: now, UpdatedAt: now}
	unrelated := &RecurringJob{ID: "job-unbound", ProjectID: &projectID, Name: "Unbound", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "work", QueueSerial: true, Enabled: true, CreatedAt: now, UpdatedAt: now}
	for _, job := range []*RecurringJob{keep, drop, unrelated} {
		if err := store.SaveJob(job); err != nil {
			t.Fatalf("SaveJob(%s): %v", job.ID, err)
		}
	}

	stored, err := store.GetJob(keep.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if stored.QueueName != "godot" {
		t.Fatalf("stored queue name = %q, want godot", stored.QueueName)
	}

	cleared, err := store.DetachQueuesFromJobs(projectID, []string{"godot"})
	if err != nil {
		t.Fatalf("DetachQueuesFromJobs: %v", err)
	}
	if cleared != 1 {
		t.Fatalf("detached rows = %d, want 1", cleared)
	}

	storedKeep, _ := store.GetJob(keep.ID)
	if storedKeep.QueueName != "godot" {
		t.Fatalf("kept loop queue = %q, want godot", storedKeep.QueueName)
	}
	storedDrop, _ := store.GetJob(drop.ID)
	if storedDrop.QueueName != "" {
		t.Fatalf("dropped loop queue = %q, want cleared", storedDrop.QueueName)
	}
	storedUnbound, _ := store.GetJob(unrelated.ID)
	if storedUnbound.QueueName != "" {
		t.Fatalf("unbound loop queue = %q, want empty", storedUnbound.QueueName)
	}
}

func TestJobIgnoreResourceLimitsRoundTrip(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	now := time.Now().UTC()
	job := &RecurringJob{ID: "job-ignore-limits", Name: "Cleanup", ScheduleHuman: "hourly", ScheduleCron: "0 * * * *",
		TaskPrompt: "clean", QueueSerial: true, Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob default: %v", err)
	}
	stored, err := store.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob default: %v", err)
	}
	if stored.IgnoreResourceLimits {
		t.Fatal("new job defaulted IgnoreResourceLimits to true")
	}

	job.IgnoreResourceLimits = true
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob opted in: %v", err)
	}
	stored, err = store.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob opted in: %v", err)
	}
	if !stored.IgnoreResourceLimits {
		t.Fatal("IgnoreResourceLimits lost on round trip")
	}
	listed, err := store.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	listedOK := false
	for _, candidate := range listed {
		if candidate.ID == job.ID {
			listedOK = candidate.IgnoreResourceLimits
		}
	}
	if !listedOK {
		t.Fatal("ListJobs lost IgnoreResourceLimits")
	}

	job.IgnoreResourceLimits = false
	if err := store.SaveJob(job); err != nil {
		t.Fatalf("SaveJob cleared: %v", err)
	}
	stored, err = store.GetJob(job.ID)
	if err != nil {
		t.Fatalf("GetJob cleared: %v", err)
	}
	if stored.IgnoreResourceLimits {
		t.Fatal("clearing IgnoreResourceLimits did not persist")
	}
}
