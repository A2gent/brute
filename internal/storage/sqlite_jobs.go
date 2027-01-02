package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// --- Recurring Jobs CRUD ---

var ErrInvalidJobOrder = errors.New("invalid job order")

const recurringJobSelectColumns = `
	id, project_id, name, schedule_human, schedule_cron, task_prompt, task_prompt_source, task_prompt_file,
	run_target,
	launch_agent_id, launch_agent_name, launch_agent_runtime, unified_agent_id, docker_agent_id,
	llm_provider, llm_model, queue_serial, queue_name, ignore_resource_limits, gate_tool, gate_params, gate_question,
	trigger_type, trigger_source, trigger_events, trigger_branches, trigger_condition, trigger_repository, trigger_agent_id, trigger_job_id, trigger_repeat_delay, webhook_endpoint_id, webhook_url, webhook_signing_secret,
	enabled, last_run_at, next_run_at, quota_wait_until, quota_wait_provider, created_at, updated_at, position
`

func scanRecurringJob(
	scan func(dest ...interface{}) error,
) (*RecurringJob, error) {
	var job RecurringJob
	var projectID sql.NullString
	var lastRunAt, nextRunAt, quotaWaitUntil sql.NullTime
	var enabled, queueSerial, ignoreResourceLimits int

	err := scan(
		&job.ID, &projectID, &job.Name, &job.ScheduleHuman, &job.ScheduleCron, &job.TaskPrompt, &job.TaskPromptSource, &job.TaskPromptFile,
		&job.RunTarget,
		&job.LaunchAgentID, &job.LaunchAgentName, &job.LaunchAgentRun, &job.UnifiedAgentID, &job.DockerAgentID,
		&job.LLMProvider, &job.LLMModel, &queueSerial, &job.QueueName, &ignoreResourceLimits, &job.GateTool, &job.GateParams, &job.GateQuestion,
		&job.TriggerType, &job.TriggerSource, &job.TriggerEvents, &job.TriggerBranches, &job.TriggerCondition, &job.TriggerRepository, &job.TriggerAgentID, &job.TriggerJobID, &job.TriggerRepeatDelay, &job.WebhookEndpointID, &job.WebhookURL, &job.WebhookSigningSecret,
		&enabled, &lastRunAt, &nextRunAt, &quotaWaitUntil, &job.QuotaWaitProvider, &job.CreatedAt, &job.UpdatedAt, &job.Position,
	)
	if err != nil {
		return nil, err
	}

	job.Enabled = enabled == 1
	job.QueueSerial = queueSerial == 1
	job.IgnoreResourceLimits = ignoreResourceLimits == 1
	setNullableString(&job.ProjectID, projectID)
	if lastRunAt.Valid {
		job.LastRunAt = &lastRunAt.Time
	}
	if nextRunAt.Valid {
		job.NextRunAt = &nextRunAt.Time
	}
	if quotaWaitUntil.Valid {
		job.QuotaWaitUntil = &quotaWaitUntil.Time
	}
	return &job, nil
}

// SaveJob saves a recurring job to the database
func (s *SQLiteStore) SaveJob(job *RecurringJob) error {
	_, err := s.db.Exec(`
		INSERT INTO recurring_jobs (`+recurringJobSelectColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			project_id = excluded.project_id,
			name = excluded.name,
			schedule_human = excluded.schedule_human,
			schedule_cron = excluded.schedule_cron,
			task_prompt = excluded.task_prompt,
			task_prompt_source = excluded.task_prompt_source,
			task_prompt_file = excluded.task_prompt_file,
			run_target = excluded.run_target,
			launch_agent_id = excluded.launch_agent_id,
			launch_agent_name = excluded.launch_agent_name,
			launch_agent_runtime = excluded.launch_agent_runtime,
			unified_agent_id = excluded.unified_agent_id,
			docker_agent_id = excluded.docker_agent_id,
			llm_provider = excluded.llm_provider,
			llm_model = excluded.llm_model,
			queue_serial = excluded.queue_serial,
			queue_name = excluded.queue_name,
			ignore_resource_limits = excluded.ignore_resource_limits,
			gate_tool = excluded.gate_tool,
			gate_params = excluded.gate_params,
			gate_question = excluded.gate_question,
			trigger_type = excluded.trigger_type,
			trigger_source = excluded.trigger_source,
			trigger_events = excluded.trigger_events,
			trigger_branches = excluded.trigger_branches,
			trigger_condition = excluded.trigger_condition,
			trigger_repository = excluded.trigger_repository,
			trigger_agent_id = excluded.trigger_agent_id,
			trigger_job_id = excluded.trigger_job_id,
			trigger_repeat_delay = excluded.trigger_repeat_delay,
			webhook_endpoint_id = excluded.webhook_endpoint_id,
			webhook_url = excluded.webhook_url,
			webhook_signing_secret = excluded.webhook_signing_secret,
			enabled = excluded.enabled,
			last_run_at = excluded.last_run_at,
			next_run_at = excluded.next_run_at,
			quota_wait_until = excluded.quota_wait_until,
			quota_wait_provider = excluded.quota_wait_provider,
			updated_at = excluded.updated_at,
			position = CASE WHEN COALESCE(recurring_jobs.project_id,'') = COALESCE(excluded.project_id,'') THEN recurring_jobs.position ELSE 0 END
	`, job.ID, nullableString(job.ProjectID), job.Name, job.ScheduleHuman, job.ScheduleCron, job.TaskPrompt, job.TaskPromptSource, job.TaskPromptFile,
		job.RunTarget,
		job.LaunchAgentID, job.LaunchAgentName, job.LaunchAgentRun, job.UnifiedAgentID, job.DockerAgentID,
		job.LLMProvider, job.LLMModel, job.QueueSerial, job.QueueName, job.IgnoreResourceLimits, job.GateTool, job.GateParams, job.GateQuestion,
		normalizeTriggerType(job.TriggerType), job.TriggerSource, job.TriggerEvents, job.TriggerBranches, job.TriggerCondition, job.TriggerRepository, job.TriggerAgentID, job.TriggerJobID, job.TriggerRepeatDelay, job.WebhookEndpointID, job.WebhookURL, job.WebhookSigningSecret,
		job.Enabled, job.LastRunAt, job.NextRunAt, job.QuotaWaitUntil, job.QuotaWaitProvider, job.CreatedAt, job.UpdatedAt, job.Position)
	if err != nil {
		return fmt.Errorf("failed to save job: %w", err)
	}
	return nil
}

// UpdateExistingJob persists post-run scheduling fields (last/next run, quota wait) only when the
// job row still exists. It is the reschedule path used by the scheduler and job runner.
// WHY: two reasons drive the narrow column set:
//  1. SaveJob uses INSERT and would resurrect a loop deleted while a run was in flight;
//     the WHERE id = ? guard here reports updated=false instead.
//  2. The caller holds a job snapshot captured at run START. Writing every column back
//     would clobber edits the user made mid-run (e.g. disabling a frequently-running loop),
//     making a toggled-off loop re-enable itself and appear to "keep coming back". So we
//     only touch the scheduling columns the run is actually responsible for.
func (s *SQLiteStore) UpdateExistingJob(job *RecurringJob) (bool, error) {
	// A schedule edited during the run already set its own next_run_at; the run only knows the old cron.
	result, err := s.db.Exec(`
		UPDATE recurring_jobs SET
			last_run_at = ?,
			next_run_at = CASE WHEN schedule_cron = ? THEN ? ELSE next_run_at END,
			quota_wait_until = ?,
			quota_wait_provider = ?,
			updated_at = ?
		WHERE id = ?
	`, job.LastRunAt, job.ScheduleCron, job.NextRunAt, job.QuotaWaitUntil, job.QuotaWaitProvider, job.UpdatedAt, job.ID)
	if err != nil {
		return false, fmt.Errorf("failed to update job: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to read job update rows: %w", err)
	}
	return rows > 0, nil
}

// GetJob retrieves a recurring job by ID
func (s *SQLiteStore) GetJob(id string) (*RecurringJob, error) {
	row := s.db.QueryRow(`
		SELECT `+recurringJobSelectColumns+`
		FROM recurring_jobs WHERE id = ?
	`, id)
	job, err := scanRecurringJob(row.Scan)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("job not found: %s", id)
	}
	if err != nil {
		return nil, err
	}
	return job, nil
}

// ListJobs lists all recurring jobs
func (s *SQLiteStore) ListJobs() ([]*RecurringJob, error) {
	rows, err := s.db.Query(`
		SELECT ` + recurringJobSelectColumns + `
		FROM recurring_jobs ORDER BY position = 0, position, created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []*RecurringJob
	for rows.Next() {
		job, err := scanRecurringJob(rows.Scan)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}

	return jobs, nil
}

func (s *SQLiteStore) SaveJobOrder(projectID string, jobIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("failed to save job order: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE recurring_jobs SET position = 0 WHERE COALESCE(project_id,'') = ?`, projectID); err != nil {
		return fmt.Errorf("failed to reset job order: %w", err)
	}
	for index, id := range jobIDs {
		result, err := tx.Exec(`UPDATE recurring_jobs SET position = ? WHERE id = ? AND COALESCE(project_id,'') = ? AND position = 0`, index+1, id, projectID)
		if err != nil {
			return fmt.Errorf("failed to save job order: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("failed to read job order rows: %w", err)
		}
		if rows != 1 {
			return fmt.Errorf("%w: job %q is unknown, repeated or belongs to another project", ErrInvalidJobOrder, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to save job order: %w", err)
	}
	return nil
}

// DeleteJob deletes a recurring job
func (s *SQLiteStore) DeleteJob(id string) error {
	_, err := s.db.Exec("DELETE FROM recurring_jobs WHERE id = ?", id)
	return err
}

// DetachQueuesFromJobs clears queue bindings pointing at queues a project no longer declares.
func (s *SQLiteStore) DetachQueuesFromJobs(projectID string, keep []string) (int64, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return 0, nil
	}
	query := `UPDATE recurring_jobs SET queue_name = '', updated_at = ?
		WHERE project_id = ? AND queue_name != ''`
	args := []interface{}{time.Now(), projectID}
	if len(keep) > 0 {
		query += ` AND queue_name NOT IN (?` + strings.Repeat(", ?", len(keep)-1) + `)`
		for _, name := range keep {
			args = append(args, strings.TrimSpace(name))
		}
	}
	result, err := s.db.Exec(query, args...)
	if err != nil {
		return 0, fmt.Errorf("failed to detach loops from removed queues: %w", err)
	}
	return result.RowsAffected()
}

// GetDueJobs returns jobs that are due to run (next_run_at <= now and enabled)
func (s *SQLiteStore) GetDueJobs(now time.Time) ([]*RecurringJob, error) {
	rows, err := s.db.Query(`
		SELECT `+recurringJobSelectColumns+`
		FROM recurring_jobs 
		WHERE enabled = 1 AND trigger_type = 'schedule' AND next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at ASC
	`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []*RecurringJob
	for rows.Next() {
		job, err := scanRecurringJob(rows.Scan)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}

	return jobs, nil
}

// --- Job Executions CRUD ---

// SaveJobExecution saves a job execution to the database
func (s *SQLiteStore) SaveJobExecution(exec *JobExecution) error {
	_, err := s.db.Exec(`
		INSERT INTO job_executions (id, job_id, session_id, status, output, error, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			job_id = excluded.job_id,
			session_id = excluded.session_id,
			status = excluded.status,
			output = excluded.output,
			error = excluded.error,
			started_at = excluded.started_at,
			finished_at = excluded.finished_at
	`, exec.ID, exec.JobID, exec.SessionID, exec.Status, exec.Output, exec.Error, exec.StartedAt, exec.FinishedAt)
	if err != nil {
		return fmt.Errorf("failed to save job execution: %w", err)
	}
	return nil
}

// GetJobExecution retrieves a job execution by ID
func (s *SQLiteStore) GetJobExecution(id string) (*JobExecution, error) {
	var exec JobExecution
	var sessionID sql.NullString
	var finishedAt sql.NullTime
	var output, execError sql.NullString

	err := s.db.QueryRow(`
		SELECT id, job_id, session_id, status, output, error, started_at, finished_at
		FROM job_executions WHERE id = ?
	`, id).Scan(&exec.ID, &exec.JobID, &sessionID, &exec.Status, &output, &execError, &exec.StartedAt, &finishedAt)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("job execution not found: %s", id)
	}
	if err != nil {
		return nil, err
	}

	if sessionID.Valid {
		exec.SessionID = sessionID.String
	}
	if output.Valid {
		exec.Output = output.String
	}
	if execError.Valid {
		exec.Error = execError.String
	}
	if finishedAt.Valid {
		exec.FinishedAt = &finishedAt.Time
	}

	return &exec, nil
}

// ListJobExecutions lists executions for a job, ordered by most recent first
func (s *SQLiteStore) ListJobExecutions(jobID string, limit int) ([]*JobExecution, error) {
	rows, err := s.db.Query(`
		SELECT id, job_id, session_id, status, output, error, started_at, finished_at
		FROM job_executions 
		WHERE job_id = ?
		ORDER BY started_at DESC
		LIMIT ?
	`, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var executions []*JobExecution
	for rows.Next() {
		var exec JobExecution
		var sessionID sql.NullString
		var finishedAt sql.NullTime
		var output, execError sql.NullString

		err := rows.Scan(&exec.ID, &exec.JobID, &sessionID, &exec.Status, &output, &execError, &exec.StartedAt, &finishedAt)
		if err != nil {
			return nil, err
		}

		if sessionID.Valid {
			exec.SessionID = sessionID.String
		}
		if output.Valid {
			exec.Output = output.String
		}
		if execError.Valid {
			exec.Error = execError.String
		}
		if finishedAt.Valid {
			exec.FinishedAt = &finishedAt.Time
		}

		executions = append(executions, &exec)
	}

	return executions, nil
}

// normalizeTriggerType keeps legacy/empty values on the cron path.
func normalizeTriggerType(value string) string {
	if value == "webhook" {
		return value
	}
	return "schedule"
}
