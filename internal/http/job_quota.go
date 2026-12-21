package http

import (
	"context"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/llm/quota"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const jobExecutionStatusWaitingQuota = "waiting_quota"

// jobQuotaWait reports whether every provider a job could run on is out of quota and,
// if so, the earliest expected reset and the provider it belongs to.
// Direct agents and the automatic router resolve providers elsewhere, so they always run.
func (s *Server) jobQuotaWait(ctx context.Context, job *storage.RecurringJob) (time.Time, string, bool) {
	if s == nil || s.config == nil || job == nil {
		return time.Time{}, "", false
	}
	probe := &session.Session{Metadata: map[string]interface{}{}}
	jobs.ApplyRunConfigToSession(probe, job)
	if s.hasDirectAgentTarget(probe) {
		return time.Time{}, "", false
	}
	providerType := s.resolveSessionProviderType(probe)
	if providerType == "" || providerType == config.ProviderAutoRouter {
		return time.Time{}, "", false
	}
	candidates := []config.FallbackChainNode{{Provider: string(providerType), Model: s.resolveSessionModel(probe, providerType)}}
	if config.IsFallbackAggregateRef(string(providerType)) || providerType == config.ProviderFallback {
		chain, err := s.fallbackNodesForSession(providerType, probe)
		if err != nil || len(chain) == 0 {
			return time.Time{}, "", false
		}
		candidates = chain
	}
	ctx, cancel := context.WithTimeout(ctx, fallbackPreflightTimeout)
	defer cancel()
	usage := s.newUsageProbe()
	now := time.Now()
	var until time.Time
	provider := ""
	for _, candidate := range candidates {
		verdict := usage.verdict(ctx, candidate.Provider, candidate.Model)
		if !verdict.skip {
			return time.Time{}, "", false
		}
		resetAt := verdict.until
		if !resetAt.After(now) {
			resetAt = now.Add(quota.DefaultBlock)
		}
		if until.IsZero() || resetAt.Before(until) {
			until, provider = resetAt, config.NormalizeProviderRef(candidate.Provider)
		}
	}
	return until, provider, true
}

// deferJobForQuota moves a scheduled run to the quota reset without creating a session.
func (s *Server) deferJobForQuota(ctx context.Context, job *storage.RecurringJob) bool {
	until, provider, blocked := s.jobQuotaWait(ctx, job)
	if !blocked {
		return false
	}
	logging.Info("Recurring job %s (%s) deferred: %s is %s", job.Name, job.ID, provider, quotaWaitReason(until))
	setJobQuotaWait(job, until, provider)
	job.UpdatedAt = time.Now()
	s.persistJobSchedule(job)
	return true
}

// jobQuotaFailure decides whether a failed run ran out of quota. It records the block and
// returns when the job should retry: the earliest reset among its candidates when all are
// blocked, otherwise the reset of the provider that failed.
func (s *Server) jobQuotaFailure(ctx context.Context, job *storage.RecurringJob, sess *session.Session, runErr error) (time.Time, string, bool) {
	if runErr == nil || isCancellationError(runErr) {
		return time.Time{}, "", false
	}
	reason := runErr.Error()
	failedProvider := ""
	if sess != nil {
		if failures := sessionProviderFailures(sess.Metadata); len(failures) > 0 {
			last := failures[len(failures)-1]
			reason += "\n" + last.Reason
			failedProvider = config.NormalizeProviderRef(last.Provider)
		}
		if failedProvider == "" {
			failedProvider = string(s.resolveSessionProviderType(sess))
		}
	}
	now := time.Now()
	resetAt, limited := quota.ParseLimit(reason, now)
	if !limited {
		return time.Time{}, "", false
	}
	recorded := s.recordQuotaBlock(failedProvider, resetAt)
	if until, provider, blocked := s.jobQuotaWait(ctx, job); blocked {
		return until, provider, true
	}
	if !recorded.After(now) {
		recorded = now.Add(quota.DefaultBlock)
	}
	return recorded, failedProvider, true
}

func setJobQuotaWait(job *storage.RecurringJob, until time.Time, provider string) {
	job.QuotaWaitUntil = &until
	job.QuotaWaitProvider = provider
	next := until
	job.NextRunAt = &next
}

func clearJobQuotaWait(job *storage.RecurringJob) {
	job.QuotaWaitUntil = nil
	job.QuotaWaitProvider = ""
}

// persistJobSchedule writes scheduling fields only; see UpdateExistingJob.
func (s *Server) persistJobSchedule(job *storage.RecurringJob) {
	updated, err := s.store.UpdateExistingJob(job)
	if err != nil {
		logging.Error("Failed to update job %s schedule: %v", job.ID, err)
		return
	}
	if !updated {
		logging.Info("Skipped schedule update for deleted job %s (%s)", job.Name, job.ID)
		return
	}
	s.publishProjectResourcesChanged("jobs", resourceProjectID(job.ProjectID))
}
