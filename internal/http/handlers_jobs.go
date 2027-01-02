// handlers_jobs.go keeps recurring-job HTTP handlers focused without changing behavior.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) normalizeJobProjectID(raw string) (*string, error) {
	projectID := strings.TrimSpace(raw)
	if projectID == "" {
		return nil, nil
	}
	if _, err := s.store.GetProject(projectID); err != nil {
		return nil, fmt.Errorf("Project not found: %w", err)
	}
	return &projectID, nil
}

func jobMatchesProject(job *storage.RecurringJob, projectID string) bool {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return true
	}
	if job == nil || job.ProjectID == nil {
		return false
	}
	return strings.TrimSpace(*job.ProjectID) == projectID
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
	jobs, err := s.store.ListJobs()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to list jobs: "+err.Error())
		return
	}

	resp := make([]JobResponse, 0, len(jobs))
	for _, job := range jobs {
		if !jobMatchesProject(job, projectID) {
			continue
		}
		resp = append(resp, s.jobToResponse(job))
	}

	s.jsonResponse(w, http.StatusOK, resp)
}

func (s *Server) handleSaveJobOrder(w http.ResponseWriter, r *http.Request) {
	var req JobOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	if len(req.JobIDs) == 0 {
		s.errorResponse(w, http.StatusBadRequest, "job_ids is required")
		return
	}
	projectID, err := s.normalizeJobProjectID(req.ProjectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.saveJobOrder(resourceProjectID(projectID), req.JobIDs); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrInvalidJobOrder) {
			status = http.StatusBadRequest
		}
		s.errorResponse(w, status, "Failed to save job order: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var req CreateJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	if req.Name == "" {
		s.errorResponse(w, http.StatusBadRequest, "Name is required")
		return
	}
	isWebhook := normalizeJobTriggerType(req.TriggerType) == jobTriggerWebhook
	if req.ScheduleText == "" && !isWebhook {
		s.errorResponse(w, http.StatusBadRequest, "Schedule text is required")
		return
	}

	projectID, projectErr := s.normalizeJobProjectID(req.ProjectID)
	if projectErr != nil {
		s.errorResponse(w, http.StatusBadRequest, projectErr.Error())
		return
	}
	// Validate before the LLM schedule parse so a typo in the queue name fails instantly.
	queueName, queueErr := s.validateJobQueueName(projectID, req.QueueName)
	if queueErr != nil {
		s.errorResponse(w, http.StatusBadRequest, queueErr.Error())
		return
	}

	taskPromptSource := jobs.NormalizeTaskPromptSource(req.TaskPromptSource)
	taskPromptFile := strings.TrimSpace(req.TaskPromptFile)
	taskPrompt := strings.TrimSpace(req.TaskPrompt)
	if taskPromptSource == jobs.TaskPromptSourceFile {
		if taskPromptFile == "" {
			s.errorResponse(w, http.StatusBadRequest, "Task prompt file is required when source is file")
			return
		}
		taskPrompt = jobs.BuildTaskPromptForFile(taskPromptFile)
	} else if taskPrompt == "" {
		s.errorResponse(w, http.StatusBadRequest, "Task prompt is required")
		return
	}

	llmProvider := normalizeJobLLMProvider(req.LLMProvider)
	if llmProvider != "" {
		if err := s.validateProviderRefForExecution(llmProvider); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Unsupported LLM provider: "+llmProvider+" ("+err.Error()+")")
			return
		}
	}

	probe := &storage.RecurringJob{ProjectID: projectID, LLMProvider: llmProvider}
	applyCreateJobRunConfig(probe, req)
	if cfgErr := s.validateJobLaunchConfig(r.Context(), probe, jobModelCatalogFetch); cfgErr != nil {
		s.jobConfigErrorResponse(w, http.StatusBadRequest, cfgErr)
		return
	}

	// Webhook-triggered loops have no cron; the scheduler skips them.
	cronExpr := ""
	if !isWebhook && strings.TrimSpace(req.ScheduleCron) != "" {
		// Loops moved from another machine keep their exact cron instead of a fresh LLM parse.
		cronExpr = strings.TrimSpace(req.ScheduleCron)
		if _, err := s.calculateNextRun(cronExpr, time.Now()); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Invalid schedule_cron: "+err.Error())
			return
		}
	} else if !isWebhook {
		parsed, err := s.parseScheduleToCron(r.Context(), req.ScheduleText)
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Failed to parse schedule: "+err.Error())
			return
		}
		cronExpr = parsed
	}

	now := time.Now()
	job := &storage.RecurringJob{
		ID:               uuid.New().String(),
		ProjectID:        projectID,
		Name:             req.Name,
		ScheduleHuman:    req.ScheduleText,
		ScheduleCron:     cronExpr,
		TaskPrompt:       taskPrompt,
		TaskPromptSource: taskPromptSource,
		TaskPromptFile:   taskPromptFile,
		LLMProvider:      llmProvider,
		Enabled:          req.Enabled,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	applyCreateJobRunConfig(job, req)
	job.QueueName = queueName
	if err := applyJobTrigger(job, req.JobTriggerFields); err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	if !isWebhook {
		if nextRun, err := s.calculateNextRun(cronExpr, now); err == nil {
			job.NextRunAt = &nextRun
		}
	}

	if err := s.saveJob(job); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to save job: "+err.Error())
		return
	}
	s.syncProjectLoopTickBaselineOnCreate(job)

	logging.Info("Created recurring job: %s (%s)", job.Name, job.ID)
	s.jsonResponse(w, http.StatusCreated, s.jobToResponse(job))
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	job, err := s.store.GetJob(jobID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Job not found: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, s.jobToResponse(job))
}

func (s *Server) handleUpdateJob(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	job, err := s.store.GetJob(jobID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Job not found: "+err.Error())
		return
	}
	previousProjectID := resourceProjectID(job.ProjectID)
	previousCron := job.ScheduleCron
	previousHuman := job.ScheduleHuman

	var req UpdateJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	if req.ProjectID != nil {
		projectID, projectErr := s.normalizeJobProjectID(*req.ProjectID)
		if projectErr != nil {
			s.errorResponse(w, http.StatusBadRequest, projectErr.Error())
			return
		}
		job.ProjectID = projectID
	}

	if req.Name != "" {
		job.Name = req.Name
	}
	if req.Enabled != nil {
		job.Enabled = *req.Enabled
	}
	if req.LLMProvider != nil {
		llmProvider := normalizeJobLLMProvider(*req.LLMProvider)
		if llmProvider != "" {
			if err := s.validateProviderRefForExecution(llmProvider); err != nil {
				s.errorResponse(w, http.StatusBadRequest, "Unsupported LLM provider: "+llmProvider+" ("+err.Error()+")")
				return
			}
		}
		job.LLMProvider = llmProvider
	}
	taskPromptSource := job.TaskPromptSource
	if req.TaskPromptSource != "" {
		taskPromptSource = jobs.NormalizeTaskPromptSource(req.TaskPromptSource)
	}
	taskPromptFile := job.TaskPromptFile
	if req.TaskPromptFile != "" {
		taskPromptFile = strings.TrimSpace(req.TaskPromptFile)
	}
	taskPrompt := job.TaskPrompt
	if req.TaskPrompt != "" {
		taskPrompt = strings.TrimSpace(req.TaskPrompt)
	}
	if taskPromptSource == jobs.TaskPromptSourceFile {
		if strings.TrimSpace(taskPromptFile) == "" {
			s.errorResponse(w, http.StatusBadRequest, "Task prompt file is required when source is file")
			return
		}
		taskPrompt = jobs.BuildTaskPromptForFile(taskPromptFile)
	} else if strings.TrimSpace(taskPrompt) == "" {
		s.errorResponse(w, http.StatusBadRequest, "Task prompt is required")
		return
	}
	job.TaskPromptSource = taskPromptSource
	job.TaskPromptFile = strings.TrimSpace(taskPromptFile)
	job.TaskPrompt = strings.TrimSpace(taskPrompt)
	applyUpdateJobRunConfig(job, req)
	if jobUpdateNeedsLaunchValidation(req) {
		if cfgErr := s.validateJobLaunchConfig(r.Context(), job, jobModelCatalogFetch); cfgErr != nil {
			s.jobConfigErrorResponse(w, http.StatusBadRequest, cfgErr)
			return
		}
	}
	// Also revalidate when the loop moves projects: the old queue may not exist in the new one.
	if req.QueueName != nil || req.ProjectID != nil {
		queueName, queueErr := s.validateJobQueueName(job.ProjectID, job.QueueName)
		if queueErr != nil {
			s.errorResponse(w, http.StatusBadRequest, queueErr.Error())
			return
		}
		job.QueueName = queueName
	}
	wasWebhook := job.TriggerType == jobTriggerWebhook
	if err := applyJobTriggerUpdate(job, req.JobTriggerUpdateFields); err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	isWebhook := job.TriggerType == jobTriggerWebhook
	if isWebhook {
		// Clear the cron so finishing a hook run cannot compute a stale next_run_at.
		job.ScheduleHuman, job.ScheduleCron, job.NextRunAt = "", "", nil
	} else if wasWebhook && req.ScheduleText == "" && strings.TrimSpace(req.ScheduleCron) == "" {
		s.errorResponse(w, http.StatusBadRequest, "Schedule text is required")
		return
	}

	if cronExpr := strings.TrimSpace(req.ScheduleCron); !isWebhook && cronExpr != "" {
		nextRun, err := s.calculateNextRun(cronExpr, time.Now())
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Invalid schedule_cron: "+err.Error())
			return
		}
		job.ScheduleHuman = req.ScheduleText
		if job.ScheduleHuman == "" {
			job.ScheduleHuman = cronExpr
		}
		job.ScheduleCron = cronExpr
		job.NextRunAt = &nextRun
	} else if !isWebhook && req.ScheduleText != "" && (req.ScheduleText != job.ScheduleHuman || wasWebhook || job.ScheduleCron == "") {
		cronExpr, err := s.parseScheduleToCron(r.Context(), req.ScheduleText)
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Failed to parse schedule: "+err.Error())
			return
		}
		job.ScheduleHuman = req.ScheduleText
		job.ScheduleCron = cronExpr

		nextRun, err := s.calculateNextRun(cronExpr, time.Now())
		if err == nil {
			job.NextRunAt = &nextRun
		}
	}

	job.UpdatedAt = time.Now()

	if err := s.saveJob(job); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to update job: "+err.Error())
		return
	}
	s.syncProjectLoopTickBaselineOnUpdate(previousProjectID, previousCron, previousHuman, job)

	logging.Info("Updated recurring job: %s (%s)", job.Name, job.ID)
	s.jsonResponse(w, http.StatusOK, s.jobToResponse(job))
}

func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	var deletedProjectID string
	if job, err := s.store.GetJob(jobID); err == nil {
		deletedProjectID = resourceProjectID(job.ProjectID)
		if job.WebhookEndpointID != "" {
			if err := s.revokeSquareWebhookEndpoint(r.Context(), job.WebhookEndpointID); err != nil {
				logging.Warn("Failed to revoke Square webhook endpoint for job %s: %v", jobID, err)
			}
		}
	}

	if err := s.deleteJob(jobID); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to delete job: "+err.Error())
		return
	}
	s.removeProjectLoopTickBaseline(deletedProjectID, jobID)

	logging.Info("Deleted recurring job: %s", jobID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRunJobNow(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	job, err := s.store.GetJob(jobID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Job not found: "+err.Error())
		return
	}

	if cfgErr := s.validateJobLaunchConfig(r.Context(), job, jobModelCatalogFetch); cfgErr != nil {
		s.jobConfigErrorResponse(w, http.StatusUnprocessableEntity, cfgErr)
		return
	}

	exec, err := s.StartJobExecutionAsync(job)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to execute job: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, s.executionToResponse(exec))
}

func (s *Server) handleListJobExecutions(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	limit := 20
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
			limit = l
		}
	}

	executions, err := s.store.ListJobExecutions(jobID, limit)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to list executions: "+err.Error())
		return
	}

	resp := make([]JobExecutionResponse, len(executions))
	for i, exec := range executions {
		resp[i] = s.executionToResponse(exec)
	}

	s.jsonResponse(w, http.StatusOK, resp)
}

func (s *Server) handleListJobSessions(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	job, err := s.store.GetJob(jobID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Job not found: "+err.Error())
		return
	}

	sessions, err := s.store.ListSessionsByJob(jobID)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to list sessions: "+err.Error())
		return
	}

	jobTriggerType := normalizeJobTriggerType(job.TriggerType)
	resp := make([]SessionListItem, len(sessions))
	for i, sess := range sessions {
		provider, model := storageSessionProviderAndModel(sess)
		routedProvider, routedModel := storageSessionRoutedProviderAndModel(sess)
		projectID := ""
		if sess.ProjectID != nil {
			projectID = *sess.ProjectID
		}
		jobID := ""
		if sess.JobID != nil {
			jobID = *sess.JobID
		}
		resp[i] = SessionListItem{
			ID:                 sess.ID,
			AgentID:            sess.AgentID,
			JobID:              jobID,
			JobTriggerType:     jobTriggerType,
			ProjectID:          projectID,
			Provider:           provider,
			Model:              model,
			RoutedProvider:     routedProvider,
			RoutedModel:        routedModel,
			Title:              sess.Title,
			Summary:            sess.Summary,
			Status:             sess.Status,
			TotalTokens:        storageSessionTotalTokens(sess),
			RunDurationSeconds: sessionRunDurationSeconds(sess.CreatedAt, sess.UpdatedAt, sess.Status),
			TaskProgress:       sess.TaskProgress,
			CreatedAt:          sess.CreatedAt,
			UpdatedAt:          sess.UpdatedAt,
			Waiting:            s.sessionWaitingPayload(sess.ID, session.Status(sess.Status)),
		}
	}

	s.jsonResponse(w, http.StatusOK, resp)
}

// jobToResponse converts a storage job to API response
func (s *Server) jobToResponse(job *storage.RecurringJob) JobResponse {
	projectID := ""
	if job.ProjectID != nil {
		projectID = strings.TrimSpace(*job.ProjectID)
	}
	unifiedAgentID, launchAgentID := s.currentAgentID(job.UnifiedAgentID, projectID), strings.TrimSpace(job.LaunchAgentID)
	if launchAgentID == strings.TrimSpace(job.UnifiedAgentID) {
		launchAgentID = unifiedAgentID
	}
	return JobResponse{
		ID:                 job.ID,
		ProjectID:          projectID,
		Name:               job.Name,
		ScheduleHuman:      job.ScheduleHuman,
		ScheduleCron:       job.ScheduleCron,
		TaskPrompt:         job.TaskPrompt,
		TaskPromptSource:   jobs.NormalizeTaskPromptSource(job.TaskPromptSource),
		TaskPromptFile:     strings.TrimSpace(job.TaskPromptFile),
		RunTarget:          jobs.NormalizeRunTarget(job.RunTarget),
		LaunchAgentID:      launchAgentID,
		LaunchAgentName:    strings.TrimSpace(job.LaunchAgentName),
		LaunchAgentRuntime: strings.TrimSpace(job.LaunchAgentRun),
		UnifiedAgentID:     unifiedAgentID,
		DockerAgentID:      strings.TrimSpace(job.DockerAgentID),
		LLMProvider:        job.LLMProvider,
		LLMModel:           strings.TrimSpace(job.LLMModel),
		QueueSerial:        job.QueueSerial,
		QueueName:          strings.TrimSpace(job.QueueName),
		GateTool:           job.GateTool,
		GateParams:         job.GateParams,
		GateQuestion:       job.GateQuestion,
		Enabled:            job.Enabled,
		LastRunAt:          job.LastRunAt,
		NextRunAt:          job.NextRunAt,
		QuotaWaitUntil:     job.QuotaWaitUntil,
		QuotaWaitProvider:  job.QuotaWaitProvider,
		Position:           job.Position,
		CreatedAt:          job.CreatedAt,
		UpdatedAt:          job.UpdatedAt,
		JobConfigStatus:    JobConfigStatus{ConfigError: s.validateJobLaunchConfig(context.Background(), job, jobModelCatalogCachedOnly)},
		JobTriggerFields:   jobTriggerFieldsFromJob(job),
		JobWebhookFields: JobWebhookFields{
			WebhookConnected:     job.WebhookEndpointID != "",
			WebhookURL:           job.WebhookURL,
			WebhookSigningSecret: job.WebhookSigningSecret,
		},
		IgnoreResourceLimits: job.IgnoreResourceLimits,
	}
}

// executionToResponse converts a storage execution to API response
func (s *Server) executionToResponse(exec *storage.JobExecution) JobExecutionResponse {
	return JobExecutionResponse{
		ID:         exec.ID,
		JobID:      exec.JobID,
		SessionID:  exec.SessionID,
		Status:     exec.Status,
		Output:     exec.Output,
		Error:      exec.Error,
		StartedAt:  exec.StartedAt,
		FinishedAt: exec.FinishedAt,
	}
}
