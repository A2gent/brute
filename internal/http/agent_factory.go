package http

import (
	"os"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/promptcache"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
)

const toolResultCompressionSettingKey = "A2GENT_TOOL_RESULT_COMPRESSION_ENABLED"
const runtimeReasoningPersistenceSettingKey = "A2GENT_CLAUDE_RUNTIME_REASONING_PERSISTENCE_ENABLED"

func (s *Server) agentConfigFromTarget(sess *session.Session, target *executionTarget, systemPrompt string, maxSteps int, temperature float64) agent.Config {
	name := ""
	if sess != nil {
		name = sess.AgentID
	}
	cfg := agent.Config{
		Name:                    name,
		Provider:                string(target.ProviderType),
		Model:                   target.Model,
		ReasoningEffort:         target.ReasoningEffort,
		SystemPrompt:            systemPrompt,
		MaxSteps:                maxSteps,
		Temperature:             temperature,
		ContextWindow:           target.ContextWindow,
		UsePreviousResponse:     target.StatefulResponses,
		UseProviderSession:      target.ProviderSessions,
		ProviderSessionIdentity: target.ProviderSessionIdentity,
		ReadOnlyExtraTools:      s.readOnlyExtraTools(sess),
	}
	if target.ProviderType == config.ProviderAnthropic {
		cfg.PersistRuntimeReasoning = s.runtimeReasoningPersistenceEnabled()
	}
	return cfg
}

func (s *Server) newAgentFromConfig(cfg agent.Config, client llm.Client, manager *tools.Manager) *agent.Agent {
	cfg.TransitionMode = s.transitionMode()
	cfg.ResolveTransitionTarget = s.resolveTransitionTarget
	cfg.PrepareContext = s.withIntegrationScope
	cfg.HasNativeTools = func(provider string) bool { return s != nil && s.config.IsAntigravityRef(provider) }
	cfg.DefaultReasoningEffort = func(provider string) string {
		if s == nil || s.config == nil {
			return ""
		}
		return strings.TrimSpace(s.config.Providers[provider].ReasoningEffort)
	}
	cfg.CompressToolResults = s.toolResultCompressionEnabled()
	cfg.RelevanceGate = s.relevanceGate()
	if s != nil && s.config != nil {
		cfg.ScreenshotKeepLatest = s.config.Tools.ScreenshotKeepLatest
	}
	cfg.ScreenshotGate = s.screenshotGate()
	cfg.ToolSelector = s.toolSelector()
	cfg.StallDetector = s.stallDetector()
	cfg.PromptCachePolicy = func(provider, model string, observedTTL time.Duration) (promptcache.Policy, bool) {
		if s == nil {
			return promptcache.PolicyFor(provider, model, "", observedTTL)
		}
		return promptCachePolicy(s.config, provider, model, observedTTL)
	}
	return agent.NewWithCompressor(cfg, client, manager, s.sessionManager, s.contextCompressor)
}

func (s *Server) toolResultCompressionEnabled() bool {
	if raw := strings.TrimSpace(os.Getenv(toolResultCompressionSettingKey)); raw != "" {
		return !strings.EqualFold(raw, "false")
	}
	if s == nil || s.store == nil {
		return true
	}
	settings, err := s.store.GetSettings()
	if err != nil || settings == nil {
		return true
	}
	raw := strings.TrimSpace(settings[toolResultCompressionSettingKey])
	if raw == "" {
		return true
	}
	return !strings.EqualFold(raw, "false")
}

func (s *Server) runtimeReasoningPersistenceEnabled() bool {
	if raw := strings.TrimSpace(os.Getenv(runtimeReasoningPersistenceSettingKey)); raw != "" {
		return !strings.EqualFold(raw, "false")
	}
	if s == nil || s.store == nil {
		return false
	}
	settings, err := s.store.GetSettings()
	if err != nil || settings == nil {
		return false
	}
	raw := strings.TrimSpace(settings[runtimeReasoningPersistenceSettingKey])
	if raw == "" {
		return false
	}
	return !strings.EqualFold(raw, "false")
}
