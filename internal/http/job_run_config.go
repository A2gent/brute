package http

import (
	"strings"

	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/storage"
)

func applyCreateJobRunConfig(job *storage.RecurringJob, req CreateJobRequest) {
	if job == nil {
		return
	}
	job.RunTarget = jobs.RunTargetAgent
	job.LaunchAgentID = strings.TrimSpace(req.LaunchAgentID)
	job.LaunchAgentName = strings.TrimSpace(req.LaunchAgentName)
	job.LaunchAgentRun = strings.TrimSpace(req.LaunchAgentRuntime)
	job.UnifiedAgentID = strings.TrimSpace(req.UnifiedAgentID)
	job.DockerAgentID = strings.TrimSpace(req.DockerAgentID)
	job.LLMProvider = normalizeJobLLMProvider(req.LLMProvider)
	job.LLMModel = strings.TrimSpace(req.LLMModel)
	job.QueueSerial = req.QueueSerial == nil || *req.QueueSerial
	job.QueueName = strings.TrimSpace(req.QueueName)
	job.IgnoreResourceLimits = req.IgnoreResourceLimits
	job.GateTool = strings.TrimSpace(req.GateTool)
	job.GateParams = strings.TrimSpace(req.GateParams)
	job.GateQuestion = strings.TrimSpace(req.GateQuestion)
}

func jobUpdateNeedsLaunchValidation(req UpdateJobRequest) bool {
	return strings.TrimSpace(req.RunTarget) != "" || req.ProjectID != nil || req.LLMProvider != nil || req.LLMModel != "" || (req.Enabled != nil && *req.Enabled)
}

func applyUpdateJobRunConfig(job *storage.RecurringJob, req UpdateJobRequest) {
	if job == nil {
		return
	}
	if strings.TrimSpace(req.RunTarget) != "" {
		job.RunTarget = jobs.RunTargetAgent
		job.LaunchAgentID = strings.TrimSpace(req.LaunchAgentID)
		job.LaunchAgentName = strings.TrimSpace(req.LaunchAgentName)
		job.LaunchAgentRun = strings.TrimSpace(req.LaunchAgentRuntime)
		job.UnifiedAgentID = strings.TrimSpace(req.UnifiedAgentID)
		job.DockerAgentID = strings.TrimSpace(req.DockerAgentID)
	}
	if req.QueueSerial != nil {
		job.QueueSerial = *req.QueueSerial
	}
	if req.QueueName != nil {
		job.QueueName = strings.TrimSpace(*req.QueueName)
	}
	if req.IgnoreResourceLimits != nil {
		job.IgnoreResourceLimits = *req.IgnoreResourceLimits
	}
	if req.GateTool != nil {
		job.GateTool = strings.TrimSpace(*req.GateTool)
	}
	if req.GateParams != nil {
		job.GateParams = strings.TrimSpace(*req.GateParams)
	}
	if req.GateQuestion != nil {
		job.GateQuestion = strings.TrimSpace(*req.GateQuestion)
	}
	if req.LLMProvider != nil {
		job.LLMProvider = normalizeJobLLMProvider(*req.LLMProvider)
	}
	if strings.TrimSpace(req.RunTarget) != "" || req.LLMModel != "" {
		job.LLMModel = strings.TrimSpace(req.LLMModel)
	}
}
