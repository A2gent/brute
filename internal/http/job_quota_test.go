package http

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/fallback"
	"github.com/A2gent/brute/internal/storage"
)

func quotaTestJob(t *testing.T, server *Server, provider string) *storage.RecurringJob {
	t.Helper()
	now := time.Now()
	job := &storage.RecurringJob{
		ID: "job-quota", Name: "nightly", ScheduleCron: "0 * * * *", TaskPrompt: "work", TaskPromptSource: "text",
		LLMProvider: provider, Enabled: true, NextRunAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := server.store.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	return job
}

func TestFallbackSkipperHonorsQuotaBlock(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	server.quotaRegistry().Record(string(config.ProviderOpenAI), time.Now().Add(2*time.Hour), time.Now())

	skip, reason, _ := server.fallbackNodeUsageSkip(context.Background(), fallback.Node{Name: string(config.ProviderOpenAI), Model: "gpt-5.5"})
	if !skip || !strings.HasPrefix(reason, "waiting for quota until ") {
		t.Fatalf("blocked provider: skip=%v reason=%q", skip, reason)
	}
	if skip, reason, _ := server.fallbackNodeUsageSkip(context.Background(), fallback.Node{Name: string(config.ProviderAnthropic), Model: "claude-opus-4-8"}); skip {
		t.Fatalf("usable provider skipped: %q", reason)
	}
}

func TestExecuteJobDefersWhenAllCandidatesOutOfQuota(t *testing.T) {
	server, _ := preflightTestServer(t, 100, time.Now().Add(3*time.Hour))
	openAIReset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	server.quotaRegistry().Record(string(config.ProviderOpenAI), openAIReset, time.Now())
	job := quotaTestJob(t, server, string(config.ProviderFallback))

	exec, err := server.ExecuteJob(context.Background(), job)
	if err != nil || exec != nil {
		t.Fatalf("ExecuteJob = %+v, %v; want deferred without execution", exec, err)
	}
	if sessions, _ := server.store.ListSessionsByJob(job.ID); len(sessions) != 0 {
		t.Fatalf("deferred job created %d session(s)", len(sessions))
	}
	if execs, _ := server.store.ListJobExecutions(job.ID, 10); len(execs) != 0 {
		t.Fatalf("deferred job recorded %d execution(s)", len(execs))
	}
	stored, err := server.store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.QuotaWaitUntil == nil || !stored.QuotaWaitUntil.Equal(openAIReset) || stored.QuotaWaitProvider != string(config.ProviderOpenAI) {
		t.Fatalf("quota wait = %v %q, want earliest reset %v of openai", stored.QuotaWaitUntil, stored.QuotaWaitProvider, openAIReset)
	}
	if stored.NextRunAt == nil || !stored.NextRunAt.Equal(openAIReset) {
		t.Fatalf("next run = %v, want quota reset %v", stored.NextRunAt, openAIReset)
	}
}

func TestExecuteJobProceedsWhenAFallbackNodeHasQuota(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	server.quotaRegistry().Record(string(config.ProviderOpenAI), time.Now().Add(time.Hour), time.Now())
	job := quotaTestJob(t, server, string(config.ProviderFallback))

	if server.deferJobForQuota(context.Background(), job) {
		t.Fatal("job deferred although the Claude node has quota")
	}
	if job.QuotaWaitUntil != nil {
		t.Fatalf("quota wait set on a runnable job: %v", job.QuotaWaitUntil)
	}
}

func TestJobRunOutOfQuotaWaitsForReset(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	job := quotaTestJob(t, server, string(config.ProviderOpenAI))
	sess, err := server.sessionManager.CreateWithJob("build", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	sess.Metadata["provider"] = string(config.ProviderOpenAI)
	runErr := errors.New(`429 {"error":{"type":"usage_limit_reached","resets_in_seconds":7200}}`)

	until, provider, waiting := server.jobQuotaFailure(context.Background(), job, sess, runErr)
	if !waiting || provider != string(config.ProviderOpenAI) || until.Sub(time.Now()) < 119*time.Minute {
		t.Fatalf("jobQuotaFailure = %v %q %v, want openai wait of about 2h", until, provider, waiting)
	}
	exec := &storage.JobExecution{ID: "exec-quota", JobID: job.ID, Status: "running", StartedAt: time.Now()}
	server.completeJobExecution(job, exec, exec.StartedAt, "", runErr, until, provider)

	if exec.Status != jobExecutionStatusWaitingQuota || exec.Error != quotaWaitReason(until) {
		t.Fatalf("execution = %q %q, want waiting_quota", exec.Status, exec.Error)
	}
	stored, err := server.store.GetJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NextRunAt == nil || !stored.NextRunAt.Equal(until) || stored.QuotaWaitProvider != string(config.ProviderOpenAI) {
		t.Fatalf("job after quota failure: next %v provider %q, want %v", stored.NextRunAt, stored.QuotaWaitProvider, until)
	}
}
