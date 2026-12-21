package http

import (
	"context"
	"fmt"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/antigravitycli"
	"github.com/A2gent/brute/internal/storage"
)

const (
	jobConfigFieldAgent           = "unified_agent_id"
	jobConfigFieldProvider        = "llm_provider"
	jobConfigFieldModel           = "llm_model"
	jobConfigFieldAgentProvider   = "agent.llm.provider"
	jobConfigFieldAgentModel      = "agent.llm.model"
	jobConfigFieldAgentEffort     = "agent.llm.reasoning_effort"
	jobLaunchValidationTimeout    = 20 * time.Second
	antigravityModelCatalogMaxAge = 5 * time.Minute
)

var validAgentReasoningEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// JobConfigError names the loop field that blocks a launch.
type JobConfigError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e *JobConfigError) Error() string {
	return "Invalid loop configuration (" + e.Field + "): " + e.Message
}

// JobConfigStatus reports, on every loop response, what would block its next launch.
type JobConfigStatus struct {
	ConfigError *JobConfigError `json:"config_error,omitempty"`
}

type jobModelCatalogMode int

const (
	jobModelCatalogCachedOnly jobModelCatalogMode = iota
	jobModelCatalogFetch
)

type antigravityModelCatalogCache struct {
	mu          sync.Mutex
	models      []string
	fetchedAt   time.Time
	refreshedAt time.Time
	refreshing  bool
}

var (
	antigravityModelCatalog = &antigravityModelCatalogCache{}
	listAntigravityModels   = antigravitycli.ListModels
)

// lookup returns the live Antigravity catalog. A failed discovery reports
// ok=false: the static fallback list is stale and must not reject models.
// Cached-only callers get the last known catalog while it refreshes behind them.
func (c *antigravityModelCatalogCache) lookup(ctx context.Context, mode jobModelCatalogMode) ([]string, bool) {
	c.mu.Lock()
	models, fresh := c.models, len(c.models) > 0 && time.Since(c.fetchedAt) < antigravityModelCatalogMaxAge
	startRefresh := !fresh && mode == jobModelCatalogCachedOnly && !c.refreshing && time.Since(c.refreshedAt) >= antigravityModelCatalogMaxAge
	if startRefresh {
		c.refreshing, c.refreshedAt = true, time.Now()
	}
	c.mu.Unlock()
	if fresh {
		return models, true
	}
	if mode == jobModelCatalogCachedOnly {
		if startRefresh {
			go c.refresh()
		}
		return models, len(models) > 0
	}
	return c.fetch(ctx)
}

func (c *antigravityModelCatalogCache) refresh() {
	ctx, cancel := context.WithTimeout(context.Background(), jobLaunchValidationTimeout)
	defer cancel()
	c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshing = false
}

func (c *antigravityModelCatalogCache) fetch(ctx context.Context) ([]string, bool) {
	models, err := listAntigravityModels(ctx, "")
	if err != nil || len(models) == 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.models, c.fetchedAt = models, time.Now()
	return models, true
}

func (c *antigravityModelCatalogCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.models, c.fetchedAt, c.refreshedAt = nil, time.Time{}, time.Time{}
}

func jobProjectID(job *storage.RecurringJob) string {
	if job == nil || job.ProjectID == nil {
		return ""
	}
	return strings.TrimSpace(*job.ProjectID)
}

// validateJobLaunchConfig checks that the loop's agent, provider, model and
// effort still resolve. WHY: agents are renamed or deleted in project repos
// while loops keep the old ID, and the run only failed after a session existed.
func (s *Server) validateJobLaunchConfig(ctx context.Context, job *storage.RecurringJob, mode jobModelCatalogMode) *JobConfigError {
	if s == nil || s.store == nil || job == nil {
		return nil
	}
	projectID := jobProjectID(job)
	var def *agentdef.Definition
	if agentID := strings.TrimSpace(job.UnifiedAgentID); agentID != "" {
		resolved, agentProjectID, err := s.definitionForUnifiedAgent(agentID, projectID)
		if err != nil {
			return &JobConfigError{Field: jobConfigFieldAgent, Message: fmt.Sprintf("agent %q is not available (renamed or deleted?): %v", agentID, err)}
		}
		if !agentVisibleInProjectSession(agentProjectID, projectID) {
			return &JobConfigError{Field: jobConfigFieldAgent, Message: fmt.Sprintf("agent %q belongs to another project", agentID)}
		}
		def = resolved
	}

	if def != nil {
		return s.validateAgentLLMConfig(ctx, def, mode)
	}
	if strings.TrimSpace(job.DockerAgentID) != "" {
		return nil
	}

	provider := normalizeJobLLMProvider(job.LLMProvider)
	if cfgErr := s.validateJobProvider(provider, jobConfigFieldProvider); cfgErr != nil {
		return cfgErr
	}
	return s.validateJobModel(ctx, provider, job.LLMModel, jobConfigFieldModel, mode)
}

// validateAgentLLMConfig mirrors how agent runs pick their LLM: the loop's own
// provider and model are ignored, and a router or Docker Model Runner bypasses
// the host provider.
func (s *Server) validateAgentLLMConfig(ctx context.Context, def *agentdef.Definition, mode jobModelCatalogMode) *JobConfigError {
	if effort := strings.ToLower(strings.TrimSpace(def.LLM.ReasoningEffort)); effort != "" && !slices.Contains(validAgentReasoningEfforts, effort) {
		return &JobConfigError{Field: jobConfigFieldAgentEffort, Message: fmt.Sprintf("reasoning effort %q is not one of %s", def.LLM.ReasoningEffort, strings.Join(validAgentReasoningEfforts, ", "))}
	}
	if def.Runtime.Type == agentdef.RuntimeRemote || strings.TrimSpace(def.LLM.Router) != "" || isDockerModelRunnerProvider(def.LLM.Provider) {
		return nil
	}
	provider := config.NormalizeProviderRef(def.LLM.Provider)
	if cfgErr := s.validateJobProvider(provider, jobConfigFieldAgentProvider); cfgErr != nil {
		return cfgErr
	}
	return s.validateJobModel(ctx, provider, def.LLM.Model, jobConfigFieldAgentModel, mode)
}

func (s *Server) validateJobProvider(provider, field string) *JobConfigError {
	if provider == "" {
		return nil
	}
	if err := s.validateProviderRefForExecution(provider); err != nil {
		return &JobConfigError{Field: field, Message: fmt.Sprintf("provider %q cannot run: %v", provider, err)}
	}
	return nil
}

func (s *Server) validateJobModel(ctx context.Context, provider, model, field string, mode jobModelCatalogMode) *JobConfigError {
	provider = firstNonEmpty(provider, config.NormalizeProviderRef(s.config.ActiveProvider))
	if strings.TrimSpace(model) == "" || !s.config.IsAntigravityRef(provider) {
		return nil
	}
	known, ok := antigravityModelCatalog.lookup(ctx, mode)
	if !ok {
		return nil
	}
	normalized := antigravitycli.NormalizeModel(model)
	if slices.Contains(known, normalized) {
		return nil
	}
	return &JobConfigError{Field: field, Message: fmt.Sprintf("Antigravity model %q is not available (known: %s)", model, strings.Join(known, ", "))}
}

func (s *Server) validateJobLaunchConfigNow(job *storage.RecurringJob) *JobConfigError {
	ctx, cancel := context.WithTimeout(context.Background(), jobLaunchValidationTimeout)
	defer cancel()
	return s.validateJobLaunchConfig(ctx, job, jobModelCatalogFetch)
}

func (s *Server) jobConfigErrorResponse(w nethttp.ResponseWriter, status int, cfgErr *JobConfigError) {
	s.jsonResponse(w, status, map[string]string{"error": cfgErr.Error(), "field": cfgErr.Field})
}
