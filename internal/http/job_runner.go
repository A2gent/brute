// job_runner.go keeps recurring-job execution helpers together after splitting server.go.
package http

import (
	"context"
	"fmt"
	"github.com/A2gent/brute/internal/hooks"
	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"strings"
	"time"
)

const defaultScheduleToCronSystemPrompt = "You convert natural-language schedules into strict 5-field cron expressions."

const defaultScheduleToCronPromptTemplate = `Convert the following natural language schedule to a standard 5-field cron expression.
Only respond with the cron expression, nothing else. No explanation, no formatting, just the cron expression.

Schedule: "{{schedule}}"

Examples:
- "every day at 7pm" -> "0 19 * * *"
- "every Monday at 9am" -> "0 9 * * 1"
- "every hour" -> "0 * * * *"
- "every weekday at 8:30am" -> "30 8 * * 1-5"
- "every 15 minutes" -> "*/15 * * * *"

Cron expression:`

// parseScheduleToCron uses the LLM to convert natural language schedule to cron expression
func (s *Server) parseScheduleToCron(ctx context.Context, scheduleText string) (string, error) {
	settings := map[string]string{}
	if s != nil && s.store != nil {
		loaded, err := s.store.GetSettings()
		if err != nil {
			logging.Warn("Failed to load settings for schedule parser: %v", err)
		} else if loaded != nil {
			settings = loaded
		}
	}
	templates := serverPromptTemplatesFromSettings(settings)
	prompt := renderPromptTemplate(templates.ScheduleToCronPromptTemplate, map[string]string{
		"schedule": scheduleText,
	})

	sess, err := s.sessionManager.Create("scheduler")
	if err != nil {
		return "", fmt.Errorf("failed to create session: %w", err)
	}
	defer s.sessionManager.Delete(sess.ID)

	sess.AddUserMessage(prompt)

	targetConfig := s.resolvePromptLLMTarget(settings, promptLLMCaseScheduleToCron)
	// Schedule parsing is auxiliary work: never classify it or store an effort decision.
	target, err := s.resolveExecutionTargetBase(ctx, targetConfig.ProviderType, targetConfig.Model, prompt, sess)
	if err != nil {
		return "", fmt.Errorf("failed to initialize provider %s: %w", targetConfig.ProviderType, err)
	}

	agentConfig := s.agentConfigFromTarget(sess, target, templates.ScheduleToCronSystemPrompt, 1, 0)

	ag := s.newAgentFromConfig(agentConfig, target.Client, s.toolManagerForSession(sess))
	cronExpr, _, err := ag.Run(ctx, sess, prompt)
	if err != nil {
		return "", fmt.Errorf("failed to parse schedule: %w", err)
	}

	cronExpr = strings.TrimSpace(cronExpr)

	fields := strings.Fields(cronExpr)
	if len(fields) != 5 {
		return "", fmt.Errorf("invalid cron expression: %s", cronExpr)
	}

	return cronExpr, nil
}

// calculateNextRun calculates the next run time based on cron expression
func (s *Server) calculateNextRun(cronExpr string, after time.Time) (time.Time, error) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	schedule, err := parser.Parse(cronExpr)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid cron expression: %w", err)
	}
	return schedule.Next(after), nil
}

// executeJob runs a job and returns the execution record
func (s *Server) executeJob(ctx context.Context, job *storage.RecurringJob) (*storage.JobExecution, error) {
	return s.ExecuteJob(ctx, job)
}

type preparedJobExecution struct {
	exec                *storage.JobExecution
	sess                *session.Session
	effectiveTaskPrompt string
	startedAt           time.Time
	queued              bool // session waits in the serial queue; the queue worker runs it
	slotReserved        bool
}

// ExecuteJob runs a recurring job using the same agent routing as chat sessions.
// It returns a nil execution when the run was deferred until provider quota resets.
func (s *Server) ExecuteJob(ctx context.Context, job *storage.RecurringJob) (*storage.JobExecution, error) {
	if s.deferJobForQuota(ctx, job) {
		return nil, nil
	}
	if decision := s.evaluateJobGate(ctx, job); !decision.Run {
		return s.recordSkippedJobExecution(job, decision.Reason)
	}
	prepared, err := s.prepareJobExecution(job, nil, s.callerHookChain(ctx))
	if err != nil {
		return nil, err
	}
	if prepared.effectiveTaskPrompt == "" {
		return prepared.exec, nil
	}
	s.finishJobExecution(ctx, job, prepared)
	return prepared.exec, nil
}

// StartJobExecutionAsync prepares a loop run and continues execution in the background.
// Manual "Run Now" uses this so the API can return session_id immediately for UI redirect.
func (s *Server) StartJobExecutionAsync(job *storage.RecurringJob) (*storage.JobExecution, error) {
	prepared, err := s.prepareJobExecution(job, nil, nil)
	if err != nil {
		return nil, err
	}
	if prepared.effectiveTaskPrompt == "" {
		return prepared.exec, nil
	}
	go s.finishJobExecution(s.sessionRunParentContext(), job, prepared)
	return prepared.exec, nil
}

// prepareJobExecution creates the execution record and session. The triggering
// hook event, when present, is appended to the task prompt; hookChain is the lineage of jobs that led here.
func (s *Server) prepareJobExecution(job *storage.RecurringJob, event *hooks.Event, hookChain []string) (*preparedJobExecution, error) {
	now := time.Now()

	exec := &storage.JobExecution{
		ID:        uuid.New().String(),
		JobID:     job.ID,
		Status:    "running",
		StartedAt: now,
	}

	if err := s.saveJobExecution(exec); err != nil {
		return nil, fmt.Errorf("failed to create execution record: %w", err)
	}

	if cfgErr := s.validateJobLaunchConfigNow(job); cfgErr != nil {
		logging.Warn("Recurring job %s (%s) not launched: %v", job.Name, job.ID, cfgErr)
		s.failJobExecution(exec, nil, cfgErr.Error())
		return &preparedJobExecution{exec: exec, startedAt: now}, nil
	}

	sess, err := s.sessionManager.CreateWithJob("build", job.ID)
	if err != nil {
		exec.Status = "failed"
		exec.Error = "Failed to create session: " + err.Error()
		finishedAt := time.Now()
		exec.FinishedAt = &finishedAt
		s.saveJobExecution(exec)
		return &preparedJobExecution{exec: exec, startedAt: now}, nil
	}
	if assignErr := s.assignSessionToJobProject(sess, job); assignErr != nil {
		logging.Warn("Failed to assign recurring job project for session %s: %v", sess.ID, assignErr)
	}

	jobs.ApplyRunConfigToSession(sess, job)
	sess.SetHookChain(hookChain)
	if event != nil && event.Root != "" {
		sess.Metadata[session.HookRootKey] = event.Root
	}
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to persist job session run config: %v", err)
	}

	exec.SessionID = sess.ID
	if err := s.saveJobExecution(exec); err != nil {
		logging.Error("Failed to link execution record to session: %v", err)
	}

	effectiveTaskPrompt, resolveErr := jobs.ResolveTaskPrompt(job, s.resolveSessionWorkDir(sess))
	if resolveErr != nil {
		s.failJobExecution(exec, sess, "Failed to resolve task instructions: "+resolveErr.Error())
		return &preparedJobExecution{exec: exec, sess: sess, startedAt: now}, nil
	}
	if event != nil {
		effectiveTaskPrompt += "\n\n" + event.PromptContext()
	}
	sess.AddUserMessage(effectiveTaskPrompt)
	slotReserved := !job.QueueSerial && s.reserveSessionSlot(sess)
	awaitsAdmission := !job.QueueSerial && !slotReserved
	if awaitsAdmission {
		sess.Metadata[sessionQueueModeMetadataKey] = sessionQueueModeSerial
		sess.Metadata[sessionQueueAutoStartKey] = true
		sess.Metadata[sessionAwaitsAdmissionKey] = true
		sess.SetStatus(session.StatusQueued)
	} else if job.QueueSerial {
		sess.Metadata[sessionQueueModeMetadataKey] = sessionQueueModeSerial
		sess.Metadata[sessionQueueAutoStartKey] = true
		setSessionQueueName(sess, job.QueueName)
		sess.SetStatus(session.StatusQueued)
	} else {
		sess.SetStatus(session.StatusRunning)
	}
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to persist job session prompt: %v", err)
	}
	if sess.Status != session.StatusQueued {
		_ = s.ensureSessionSystemPromptSnapshot(sess)
	}
	if job.QueueSerial || awaitsAdmission {
		s.triggerSerialSessionQueueForSession(sess)
	}

	return &preparedJobExecution{
		exec:                exec,
		sess:                sess,
		effectiveTaskPrompt: effectiveTaskPrompt,
		startedAt:           now,
		queued:              job.QueueSerial || awaitsAdmission,
		slotReserved:        slotReserved,
	}, nil
}

func (s *Server) finishJobExecution(ctx context.Context, job *storage.RecurringJob, prepared *preparedJobExecution) {
	if prepared != nil && prepared.slotReserved && prepared.sess != nil {
		defer s.releaseSessionSlot(prepared.sess.ID)
	}
	if prepared == nil || prepared.exec == nil || prepared.sess == nil || prepared.effectiveTaskPrompt == "" {
		return
	}

	exec := prepared.exec
	sess := prepared.sess
	effectiveTaskPrompt := prepared.effectiveTaskPrompt
	now := prepared.startedAt

	var runErr error
	var output string
	failedSess := sess
	if prepared.queued {
		// The serial queue worker runs the session; wait for it to leave queued/running.
		final, err := s.waitForQueuedJobSession(ctx, sess.ID)
		if err != nil {
			runErr = err
		} else if final.Status == session.StatusFailed {
			runErr = fmt.Errorf("session finished with status %s", final.Status)
		}
		if final != nil {
			output = lastAssistantContent(final)
			failedSess = final
		}
	} else {
		result, err := s.runSessionWithoutStreaming(ctx, sess, effectiveTaskPrompt)
		runErr = err
		if finalizeErr := s.finalizeSessionRunWithoutStreaming(ctx, sess, result, runErr); finalizeErr != nil && !isCancellationError(finalizeErr) {
			if until, provider, waiting := s.jobQuotaFailure(ctx, job, sess, finalizeErr); waiting {
				s.completeJobExecution(job, exec, now, "", nil, until, provider)
				return
			}
			s.failJobExecution(exec, sess, finalizeErr.Error())
			return
		}
		output = result.Content
	}

	until, provider, _ := s.jobQuotaFailure(ctx, job, failedSess, runErr)
	s.completeJobExecution(job, exec, now, output, runErr, until, provider)
}

// completeJobExecution stores the run outcome and the next run. A non-zero quotaUntil
// marks a run that ran out of quota: it waits for the reset instead of failing per tick.
func (s *Server) completeJobExecution(job *storage.RecurringJob, exec *storage.JobExecution, startedAt time.Time, output string, runErr error, quotaUntil time.Time, quotaProvider string) {
	finishedAt := time.Now()
	exec.FinishedAt = &finishedAt
	switch {
	case !quotaUntil.IsZero():
		exec.Status = jobExecutionStatusWaitingQuota
		exec.Error = quotaWaitReason(quotaUntil)
	case runErr != nil:
		exec.Status = "failed"
		exec.Error = runErr.Error()
	default:
		exec.Status = "success"
		output := strings.TrimSpace(output)
		if len(output) > 10000 {
			exec.Output = output[:10000] + "... (truncated)"
		} else {
			exec.Output = output
		}
	}

	if err := s.saveJobExecution(exec); err != nil {
		logging.Error("Failed to update execution record: %v", err)
	}

	job.LastRunAt = &startedAt
	clearJobQuotaWait(job)
	// Missed ticks are not replayed: the next run follows the cron from this attempt.
	if nextRun, err := s.calculateNextRun(job.ScheduleCron, startedAt); err == nil {
		job.NextRunAt = &nextRun
	}
	if !quotaUntil.IsZero() && job.TriggerType != "webhook" {
		setJobQuotaWait(job, quotaUntil, quotaProvider)
	}
	job.UpdatedAt = startedAt
	// WHY: UPDATE-only so finishing a run cannot recreate a loop the user already deleted.
	s.persistJobSchedule(job)
}

func (s *Server) failJobExecution(exec *storage.JobExecution, sess *session.Session, message string) {
	exec.Status = "failed"
	exec.Error = message
	finishedAt := time.Now()
	exec.FinishedAt = &finishedAt

	if sess != nil {
		if strings.TrimSpace(sess.Title) == "" {
			sess.SetTitle("Recurring job failed")
		}
		if strings.TrimSpace(message) != "" {
			sess.AddAssistantMessage(message, nil)
		}
		sess.SetStatus(session.StatusFailed)
		if err := s.sessionManager.Save(sess); err != nil {
			logging.Warn("Failed to mark job session failed: %v", err)
		}
	}

	if err := s.saveJobExecution(exec); err != nil {
		logging.Error("Failed to update execution record: %v", err)
	}
}

func (s *Server) assignSessionToJobProject(sess *session.Session, job *storage.RecurringJob) error {
	if sess == nil || job == nil || job.ProjectID == nil {
		return nil
	}
	projectID := strings.TrimSpace(*job.ProjectID)
	if projectID == "" {
		return nil
	}
	if _, err := s.store.GetProject(projectID); err != nil {
		return fmt.Errorf("job project not found: %w", err)
	}
	sess.ProjectID = &projectID
	return s.sessionManager.Save(sess)
}

// waitForQueuedJobSession blocks until a serially queued loop session is no longer queued or running.
func (s *Server) waitForQueuedJobSession(ctx context.Context, sessionID string) (*session.Session, error) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		sess, err := s.sessionManager.Get(sessionID)
		if err != nil {
			return nil, fmt.Errorf("queued loop session %s unavailable: %w", sessionID, err)
		}
		if sess.Status != session.StatusQueued && sess.Status != session.StatusRunning {
			return sess, nil
		}
		select {
		case <-ctx.Done():
			return sess, ctx.Err()
		case <-ticker.C:
		}
	}
}

func lastAssistantContent(sess *session.Session) string {
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if sess.Messages[i].Role == "assistant" && strings.TrimSpace(sess.Messages[i].Content) != "" {
			return sess.Messages[i].Content
		}
	}
	return ""
}
