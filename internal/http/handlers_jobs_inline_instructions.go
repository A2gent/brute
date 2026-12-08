package http

import (
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/logging"
	"github.com/go-chi/chi/v5"
)

func (s *Server) handleInlineJobInstructions(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")

	job, err := s.store.GetJob(jobID)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "Job not found: "+err.Error())
		return
	}
	if jobs.NormalizeTaskPromptSource(job.TaskPromptSource) != jobs.TaskPromptSourceFile {
		s.errorResponse(w, http.StatusBadRequest, "Loop instructions are not loaded from a file")
		return
	}

	content, err := os.ReadFile(strings.TrimSpace(job.TaskPromptFile))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read instruction file: "+err.Error())
		return
	}
	text := strings.TrimSpace(string(content))
	if text == "" {
		s.errorResponse(w, http.StatusBadRequest, "Instruction file is empty")
		return
	}

	job.TaskPromptSource = jobs.TaskPromptSourceText
	job.TaskPromptFile = ""
	job.TaskPrompt = text
	job.UpdatedAt = time.Now()

	if err := s.saveJob(job); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to update job: "+err.Error())
		return
	}

	logging.Info("Inlined instruction file into recurring job: %s (%s)", job.Name, job.ID)
	s.jsonResponse(w, http.StatusOK, s.jobToResponse(job))
}
