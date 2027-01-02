package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	projectLoopTickMinutesKey   = "A2GENT_PROJECT_LOOP_TICK_MINUTES"
	projectLoopTickBaselinesKey = "A2GENT_PROJECT_LOOP_TICK_BASELINES_JSON"
)

type projectLoopTickBaseline struct {
	ScheduleCron  string `json:"schedule_cron"`
	ScheduleHuman string `json:"schedule_human"`
	TickMinutes   int    `json:"tick_minutes"`
}

type ProjectLoopTickResponse struct {
	ProjectID           string  `json:"project_id"`
	TickMinutes         int     `json:"tick_minutes"`
	BaselineTickMinutes int     `json:"baseline_tick_minutes"`
	MinTickMinutes      int     `json:"min_tick_minutes"`
	MaxTickMinutes      int     `json:"max_tick_minutes"`
	ScaleFactor         float64 `json:"scale_factor"`
}

type UpdateProjectLoopTickRequest struct {
	TickMinutes int `json:"tick_minutes"`
}

type ProjectLoopTickUpdateResponse struct {
	ProjectLoopTickResponse
	UpdatedCount int           `json:"updated_count"`
	SkippedCount int           `json:"skipped_count"`
	Jobs         []JobResponse `json:"jobs"`
}

func projectLoopTickMinutes(project *storage.Project) int {
	if project == nil || project.Settings == nil {
		return jobs.DefaultProjectLoopTickMinutes
	}
	raw := strings.TrimSpace(project.Settings[projectLoopTickMinutesKey])
	if raw == "" {
		return jobs.DefaultProjectLoopTickMinutes
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < jobs.MinProjectLoopTickMinutes || parsed > jobs.MaxProjectLoopTickMinutes {
		return jobs.DefaultProjectLoopTickMinutes
	}
	return parsed
}

func parseProjectLoopTickBaselines(project *storage.Project) map[string]projectLoopTickBaseline {
	out := make(map[string]projectLoopTickBaseline)
	if project == nil || project.Settings == nil {
		return out
	}
	raw := strings.TrimSpace(project.Settings[projectLoopTickBaselinesKey])
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return make(map[string]projectLoopTickBaseline)
	}
	return out
}

func buildProjectLoopTickResponse(projectID string, tickMinutes int) ProjectLoopTickResponse {
	return ProjectLoopTickResponse{
		ProjectID:           projectID,
		TickMinutes:         tickMinutes,
		BaselineTickMinutes: jobs.DefaultProjectLoopTickMinutes,
		MinTickMinutes:      jobs.MinProjectLoopTickMinutes,
		MaxTickMinutes:      jobs.MaxProjectLoopTickMinutes,
		ScaleFactor:         float64(jobs.DefaultProjectLoopTickMinutes) / float64(tickMinutes),
	}
}

func preserveProjectLoopTickSettings(target, previous map[string]string) {
	if target == nil || previous == nil {
		return
	}
	for _, key := range []string{projectLoopTickMinutesKey, projectLoopTickBaselinesKey} {
		if _, exists := target[key]; !exists {
			if val, prevExists := previous[key]; prevExists && strings.TrimSpace(val) != "" {
				target[key] = val
			}
		}
	}
}

func (s *Server) saveProjectLoopTickBaselines(project *storage.Project, baselines map[string]projectLoopTickBaseline) error {
	if project.Settings == nil {
		project.Settings = make(map[string]string)
	}
	if len(baselines) == 0 {
		delete(project.Settings, projectLoopTickBaselinesKey)
	} else {
		encoded, err := json.Marshal(baselines)
		if err != nil {
			return err
		}
		project.Settings[projectLoopTickBaselinesKey] = string(encoded)
	}
	project.UpdatedAt = time.Now()
	return s.store.SaveProject(project)
}

func (s *Server) removeProjectLoopTickBaseline(projectID, jobID string) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" || strings.TrimSpace(jobID) == "" {
		return
	}
	project, err := s.store.GetProject(projectID)
	if err != nil || project == nil {
		return
	}
	baselines := parseProjectLoopTickBaselines(project)
	if _, exists := baselines[jobID]; !exists {
		return
	}
	delete(baselines, jobID)
	if err := s.saveProjectLoopTickBaselines(project, baselines); err != nil {
		logging.Warn("Failed to prune loop tick baseline for project %s: %v", projectID, err)
	}
}

func (s *Server) syncProjectLoopTickBaselineOnCreate(job *storage.RecurringJob) {
	if job == nil || job.TriggerType == jobTriggerWebhook || strings.TrimSpace(job.ScheduleCron) == "" {
		return
	}
	projectID := resourceProjectID(job.ProjectID)
	if projectID == "" {
		return
	}
	project, err := s.store.GetProject(projectID)
	if err != nil || project == nil {
		return
	}
	tick := projectLoopTickMinutes(project)
	baselines := parseProjectLoopTickBaselines(project)
	if tick == jobs.DefaultProjectLoopTickMinutes && len(baselines) == 0 {
		return
	}
	baselines[job.ID] = projectLoopTickBaseline{
		ScheduleCron:  job.ScheduleCron,
		ScheduleHuman: job.ScheduleHuman,
		TickMinutes:   tick,
	}
	if err := s.saveProjectLoopTickBaselines(project, baselines); err != nil {
		logging.Warn("Failed to record loop tick baseline for job %s: %v", job.ID, err)
	}
}

func (s *Server) syncProjectLoopTickBaselineOnUpdate(previousProjectID, previousCron, previousHuman string, job *storage.RecurringJob) {
	if job == nil {
		return
	}
	currentProjectID := resourceProjectID(job.ProjectID)
	if previousProjectID != "" && previousProjectID != currentProjectID {
		s.removeProjectLoopTickBaseline(previousProjectID, job.ID)
	}
	if currentProjectID == "" {
		return
	}
	if job.TriggerType == jobTriggerWebhook || strings.TrimSpace(job.ScheduleCron) == "" {
		s.removeProjectLoopTickBaseline(currentProjectID, job.ID)
		return
	}
	if previousProjectID == currentProjectID && previousCron == job.ScheduleCron && previousHuman == job.ScheduleHuman {
		return
	}
	project, err := s.store.GetProject(currentProjectID)
	if err != nil || project == nil {
		return
	}
	tick := projectLoopTickMinutes(project)
	baselines := parseProjectLoopTickBaselines(project)
	if tick == jobs.DefaultProjectLoopTickMinutes && len(baselines) == 0 {
		return
	}
	baselines[job.ID] = projectLoopTickBaseline{
		ScheduleCron:  job.ScheduleCron,
		ScheduleHuman: job.ScheduleHuman,
		TickMinutes:   tick,
	}
	if err := s.saveProjectLoopTickBaselines(project, baselines); err != nil {
		logging.Warn("Failed to sync loop tick baseline for job %s: %v", job.ID, err)
	}
}

func (s *Server) handleGetProjectLoopTick(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(chi.URLParam(r, "projectID"))
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Project not found: "+err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, buildProjectLoopTickResponse(project.ID, projectLoopTickMinutes(project)))
}

func (s *Server) handleUpdateProjectLoopTick(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(chi.URLParam(r, "projectID"))
	project, err := s.store.GetProject(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Project not found: "+err.Error())
		return
	}

	var req UpdateProjectLoopTickRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	if req.TickMinutes < jobs.MinProjectLoopTickMinutes {
		s.errorResponse(w, http.StatusBadRequest, fmt.Sprintf("Tick must be at least %d minutes; use a hook for faster triggers", jobs.MinProjectLoopTickMinutes))
		return
	}
	if req.TickMinutes > jobs.MaxProjectLoopTickMinutes {
		s.errorResponse(w, http.StatusBadRequest, fmt.Sprintf("Tick must be at most %d minutes", jobs.MaxProjectLoopTickMinutes))
		return
	}

	oldTick := projectLoopTickMinutes(project)
	baselines := parseProjectLoopTickBaselines(project)

	allJobs, err := s.store.ListJobs()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to list jobs: "+err.Error())
		return
	}

	now := time.Now()
	activeIDs := make(map[string]struct{})
	projectJobs := make([]*storage.RecurringJob, 0)
	updatedCount := 0
	skippedCount := 0

	for _, job := range allJobs {
		if !jobMatchesProject(job, project.ID) {
			continue
		}
		projectJobs = append(projectJobs, job)
		if job.TriggerType == jobTriggerWebhook || strings.TrimSpace(job.ScheduleCron) == "" {
			continue
		}
		activeIDs[job.ID] = struct{}{}

		base, exists := baselines[job.ID]
		if !exists || strings.TrimSpace(base.ScheduleCron) == "" {
			base = projectLoopTickBaseline{
				ScheduleCron:  job.ScheduleCron,
				ScheduleHuman: job.ScheduleHuman,
				TickMinutes:   oldTick,
			}
			baselines[job.ID] = base
		}

		scaledCron, scaledHuman, ok := jobs.ScaleSchedule(base.ScheduleCron, base.ScheduleHuman, base.TickMinutes, req.TickMinutes)
		if !ok {
			skippedCount++
			continue
		}

		if job.ScheduleCron != scaledCron || job.ScheduleHuman != scaledHuman {
			job.ScheduleCron = scaledCron
			job.ScheduleHuman = scaledHuman
			if nextRun, calcErr := s.calculateNextRun(scaledCron, now); calcErr == nil {
				job.NextRunAt = &nextRun
			}
			job.UpdatedAt = now
			if err := s.store.SaveJob(job); err != nil {
				s.errorResponse(w, http.StatusInternalServerError, "Failed to update job schedule: "+err.Error())
				return
			}
			updatedCount++
		}
	}

	for id := range baselines {
		if _, alive := activeIDs[id]; !alive {
			delete(baselines, id)
		}
	}

	if project.Settings == nil {
		project.Settings = make(map[string]string)
	}
	project.Settings[projectLoopTickMinutesKey] = strconv.Itoa(req.TickMinutes)
	if len(baselines) == 0 {
		delete(project.Settings, projectLoopTickBaselinesKey)
	} else {
		encoded, err := json.Marshal(baselines)
		if err != nil {
			s.errorResponse(w, http.StatusInternalServerError, "Failed to encode loop tick baselines: "+err.Error())
			return
		}
		project.Settings[projectLoopTickBaselinesKey] = string(encoded)
	}
	project.UpdatedAt = now

	if err := s.store.SaveProject(project); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to save project loop tick: "+err.Error())
		return
	}

	s.publishProjectResourcesChanged("jobs", project.ID)

	jobResponses := make([]JobResponse, 0, len(projectJobs))
	for _, job := range projectJobs {
		jobResponses = append(jobResponses, s.jobToResponse(job))
	}

	s.jsonResponse(w, http.StatusOK, ProjectLoopTickUpdateResponse{
		ProjectLoopTickResponse: buildProjectLoopTickResponse(project.ID, req.TickMinutes),
		UpdatedCount:            updatedCount,
		SkippedCount:            skippedCount,
		Jobs:                    jobResponses,
	})
}
