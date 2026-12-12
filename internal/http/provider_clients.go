// provider_clients.go keeps provider resolution and client construction together after splitting server.go.
package http

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/codexauth"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/anthropic"
	"github.com/A2gent/brute/internal/llm/antigravitycli"
	"github.com/A2gent/brute/internal/llm/chromenano"
	"github.com/A2gent/brute/internal/llm/claudecli"
	"github.com/A2gent/brute/internal/llm/cursorcli"
	"github.com/A2gent/brute/internal/llm/fallback"
	"github.com/A2gent/brute/internal/llm/gemini"
	"github.com/A2gent/brute/internal/llm/jev"
	"github.com/A2gent/brute/internal/llm/kimicli"
	"github.com/A2gent/brute/internal/llm/lmstudio"
	"github.com/A2gent/brute/internal/llm/openaicodex"
	"github.com/A2gent/brute/internal/llm/retry"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

const llmProviderProxyEnabledSettingKey = "A2GENT_LLM_PROVIDER_PROXY_ENABLED"

func normalizeJobLLMProvider(raw string) string {
	return config.NormalizeProviderRef(raw)
}

func (s *Server) resolveJobProviderType(job *storage.RecurringJob) config.ProviderType {
	if job != nil {
		provider := normalizeJobLLMProvider(job.LLMProvider)
		if provider != "" {
			return config.ProviderType(provider)
		}
	}
	return config.ProviderType(config.NormalizeProviderRef(s.config.ActiveProvider))
}

func normalizeModelForProvider(providerType config.ProviderType, model string) string {
	if providerType == config.ProviderOpenAICodex {
		return openaicodex.NormalizeModelID(model)
	}
	return strings.TrimSpace(model)
}

func (s *Server) resolveModelForProvider(providerType config.ProviderType) string {
	if config.IsFallbackAggregateRef(string(providerType)) || providerType == config.ProviderFallback || providerType == config.ProviderAutoRouter {
		return ""
	}
	ref := config.NormalizeProviderRef(string(providerType))
	provider := s.config.Providers[ref]
	if strings.TrimSpace(provider.Model) != "" {
		return normalizeModelForProvider(providerType, provider.Model)
	}

	if def := config.GetProviderDefinitionForRef(ref); def != nil && strings.TrimSpace(def.DefaultModel) != "" {
		return normalizeModelForProvider(providerType, def.DefaultModel)
	}

	return normalizeModelForProvider(providerType, s.config.DefaultModel)
}

func (s *Server) resolveCreateSessionModel(providerRef string, rawModel string) string {
	providerType := config.ProviderType(config.NormalizeProviderRef(providerRef))
	model := normalizeModelForProvider(providerType, rawModel)
	if model != "" {
		return model
	}

	if providerType == config.ProviderLMStudio {
		provider := s.config.Providers[string(config.ProviderLMStudio)]
		// LM Studio can validly run without a configured model and choose one at
		// request time. Do not fall through to the global DefaultModel, because that
		// can display impossible pairs such as lmstudio / kimi-k2.5.
		return strings.TrimSpace(provider.Model)
	}

	return s.resolveModelForProvider(providerType)
}

func (s *Server) resolveSessionProviderType(sess *session.Session) config.ProviderType {
	if sess != nil && sess.Metadata != nil {
		if raw, ok := sess.Metadata["provider"]; ok {
			if provider, ok := raw.(string); ok && strings.TrimSpace(provider) != "" {
				return config.ProviderType(config.NormalizeProviderRef(provider))
			}
		}
	}
	return config.ProviderType(s.defaultSessionProviderRef())
}

func (s *Server) assignSessionProviderIfUnset(sess *session.Session) bool {
	if sess == nil || s.hasDirectAgentTarget(sess) {
		return false
	}
	if existing, _ := sessionProviderAndModel(sess); existing != "" {
		return false
	}
	if sess.Metadata == nil {
		sess.Metadata = make(map[string]interface{})
	}
	providerRef := ""
	rawModel := ""
	if subAgentID := strings.TrimSpace(sessionMetadataString(sess.Metadata, "sub_agent_id")); subAgentID != "" && s.store != nil {
		if sa, err := s.store.GetSubAgent(subAgentID); err == nil && sa != nil {
			if strings.TrimSpace(sa.Name) != "" {
				sess.Metadata["sub_agent_name"] = sa.Name
			}
			if p := config.NormalizeProviderRef(sa.Provider); p != "" {
				providerRef = p
				rawModel = strings.TrimSpace(sa.Model)
			}
		}
	}
	if providerRef == "" {
		providerRef = s.defaultSessionProviderRef()
	}
	if providerRef == "" {
		return false
	}
	sess.Metadata["provider"] = providerRef
	sess.Metadata["model"] = s.resolveCreateSessionModel(providerRef, rawModel)
	return true
}

func (s *Server) resolveSessionModel(sess *session.Session, providerType config.ProviderType) string {
	if sess != nil && sess.Metadata != nil {
		if raw, ok := sess.Metadata["model"]; ok {
			if model, ok := raw.(string); ok && strings.TrimSpace(model) != "" {
				return normalizeModelForProvider(providerType, model)
			}
		}
	}
	return s.resolveModelForProvider(providerType)
}

func (s *Server) resolveContextWindowForProvider(providerType config.ProviderType, model string) int {
	if providerType == config.ProviderAutoRouter {
		return 0
	}
	ref := config.NormalizeProviderRef(string(providerType))
	provider := s.config.Providers[ref]
	if config.IsFallbackAggregateRef(string(providerType)) || providerType == config.ProviderFallback {
		chain, err := s.fallbackNodesForProvider(providerType)
		if err != nil {
			return 0
		}
		minContext := 0
		for _, node := range chain {
			nodeRef := config.NormalizeProviderRef(node.Provider)
			if config.GetProviderDefinitionForRef(nodeRef) == nil {
				continue
			}
			window := config.ResolveContextWindowForRef(nodeRef, s.config.Providers[nodeRef], node.Model)
			if window <= 0 {
				continue
			}
			if minContext == 0 || window < minContext {
				minContext = window
			}
		}
		return minContext
	}
	return config.ResolveContextWindowForRef(ref, provider, model)
}

// resolveSessionContextWindow returns the window of the fallback node the
// session will actually start on. WHY: the chain-wide minimum made e.g. GPT-6.1
// Sol report 128K because a later OpenRouter node uses that default. Switching to
// a later node always goes through a provider transition, which re-resolves the
// window and pauses if the rebuilt context does not fit, so the minimum is not
// needed for safety.
func (s *Server) resolveSessionContextWindow(providerType config.ProviderType, model string, sess *session.Session) int {
	if config.IsFallbackAggregateRef(string(providerType)) || providerType == config.ProviderFallback {
		if chain, err := s.fallbackNodesForSession(providerType, sess); err == nil {
			if idx := sessionFallbackStartIndex(sess, providerType); idx >= 0 && idx < len(chain) {
				if window := s.fallbackNodeContextWindow(chain[idx]); window > 0 {
					return window
				}
			}
		}
	}
	return s.resolveContextWindowForProvider(providerType, model)
}

func (s *Server) fallbackNodeContextWindow(node config.FallbackChainNode) int {
	nodeRef := config.NormalizeProviderRef(node.Provider)
	if config.GetProviderDefinitionForRef(nodeRef) == nil {
		return 0
	}
	return config.ResolveContextWindowForRef(nodeRef, s.config.Providers[nodeRef], node.Model)
}

func (s *Server) providerStatefulResponses(providerType config.ProviderType) bool {
	provider := s.config.Providers[string(providerType)]
	return s.providerStatefulResponsesForConfig(providerType, provider.StatefulResponses)
}

func (s *Server) providerStatefulResponsesForConfig(providerType config.ProviderType, configured *bool) bool {
	return providerType == config.ProviderOpenAI && configured != nil && *configured
}

func (s *Server) providerSessionPersistence(providerType config.ProviderType) bool {
	provider := s.config.Providers[string(providerType)]
	return s.providerSessionPersistenceForConfig(providerType, provider.StatefulResponses)
}

func (s *Server) providerSessionPersistenceForConfig(providerType config.ProviderType, configured *bool) bool {
	if !config.IsClaudeProviderRef(string(providerType)) && providerType != config.ProviderCursor {
		return false
	}
	if configured != nil {
		return *configured
	}
	return true
}

func (s *Server) syncOpenAICodexOAuthFromCache() bool {
	if s == nil || s.config == nil {
		return false
	}
	oauth, _, err := codexauth.Load("")
	if err != nil || oauth == nil || strings.TrimSpace(oauth.AccessToken) == "" {
		return false
	}
	provider := s.config.Providers[string(config.ProviderOpenAICodex)]
	current := ""
	if provider.OAuth != nil {
		current = strings.TrimSpace(provider.OAuth.AccessToken)
	}
	if current == strings.TrimSpace(oauth.AccessToken) {
		return true
	}
	// WHY: Codex CLI refreshes ~/.codex/auth.json automatically during use. Brute
	// must not keep using an older copied token snapshot from config after that.
	provider.OAuth = oauth
	s.config.Providers[string(config.ProviderOpenAICodex)] = provider
	return true
}
func (s *Server) createLLMClient(providerType config.ProviderType, model string, sess *session.Session) (llm.Client, error) {
	if providerType == config.ProviderAutoRouter {
		return nil, fmt.Errorf("automatic router requires dynamic prompt routing")
	}
	if config.IsFallbackAggregateRef(string(providerType)) {
		// WHY: aggregate definitions live only on the host. A child with a parent
		// proxy must forward the opaque ref instead of expanding a missing chain.
		modelName := strings.TrimSpace(model)
		if modelName == "" {
			modelName = s.resolveModelForProvider(providerType)
		}
		if client, ok := s.createParentProxyLLMClient(providerType, modelName); ok {
			return client, nil
		}
	}
	if config.IsFallbackAggregateRef(string(providerType)) || providerType == config.ProviderFallback {
		return s.createFallbackChainClient(providerType, sess)
	}
	client, err := s.createBaseLLMClientForSession(providerType, model, sess)
	if err != nil {
		return nil, err
	}
	retries := s.config.LLMRetries
	return retry.Wrap(client, retry.WithMaxRetries(retries)), nil
}

// cursorcliOptions wires the shared MCP bridge into Cursor Agent CLI.
// The hook JSON is the Claude --mcp-config payload; cursorcli turns it into
// a temp plugin because Cursor has no inline MCP config flag.
func (s *Server) cursorcliOptions(workDir, apiKey string) cursorcli.Options {
	return cursorcli.Options{
		WorkDir:   workDir,
		APIKey:    apiKey,
		MCPBridge: s.claudecliMCPBridgeHook,
	}
}

func (s *Server) createBaseLLMClientForSession(providerType config.ProviderType, model string, sess *session.Session) (llm.Client, error) {
	modelName := strings.TrimSpace(model)
	if modelName == "" {
		modelName = s.resolveModelForProvider(providerType)
	}
	if client, ok := s.createParentProxyLLMClient(providerType, modelName); ok {
		return client, nil
	}
	if config.IsClaudeProviderRef(string(providerType)) {
		opts := s.claudecliOptionsForRef(string(providerType))
		opts.WorkDir = s.resolveSessionWorkDir(sess)
		// The CLI's own Bash tool must see the worktree slot env too (isolated tests, ports).
		if wt := s.sessionWorktree(sess); wt != nil {
			base := opts.Environment
			if len(base) == 0 {
				base = os.Environ()
			}
			opts.Environment = append(append([]string{}, base...), s.sessionWorktreeEnv(wt)...)
		}
		return claudecli.NewClientWithOptions(modelName, opts), nil
	}
	if providerType == config.ProviderKimiCLI {
		return kimicli.NewClient(modelName, s.resolveSessionWorkDir(sess)), nil
	}
	if providerType == config.ProviderCursor {
		provider := s.config.Providers[string(providerType)]
		return cursorcli.NewClientWithOptions(modelName, s.cursorcliOptions(
			s.resolveSessionWorkDir(sess),
			firstNonEmpty(strings.TrimSpace(provider.APIKey), s.apiKeyFromEnv(providerType)),
		)), nil
	}
	if s.config.IsAntigravityRef(string(providerType)) {
		return s.newAntigravityClient(modelName, s.resolveSessionWorkDir(sess)), nil
	}
	return s.createBaseLLMClient(providerType, modelName)
}

func (s *Server) createBaseLLMClient(providerType config.ProviderType, model string) (llm.Client, error) {
	def := config.GetProviderDefinitionForRef(string(providerType))
	if def == nil {
		return nil, fmt.Errorf("unknown provider: %s", providerType)
	}
	if providerType == config.ProviderFallback {
		return nil, fmt.Errorf("fallback aggregate is not a direct provider")
	}

	provider := s.config.Providers[string(providerType)]
	baseURL := strings.TrimSpace(provider.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(def.DefaultURL)
	}
	envURLKeys := []string{strings.ToUpper(string(providerType)) + "_BASE_URL"}
	if providerType == config.ProviderLMStudio {

		envURLKeys = append([]string{"LM_STUDIO_BASE_URL"}, envURLKeys...)
	}
	for _, key := range envURLKeys {
		if envURL := strings.TrimSpace(os.Getenv(key)); envURL != "" {
			baseURL = envURL
			break
		}
	}
	if envURL := strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")); envURL != "" && providerType == config.ProviderKimi {
		baseURL = envURL
	}
	if providerType == config.ProviderOpenAICodex {
		lower := strings.ToLower(strings.TrimSpace(baseURL))
		if lower == "" || strings.Contains(lower, "api.openai.com") {
			baseURL = strings.TrimSpace(def.DefaultURL)
		}
	}
	modelName := strings.TrimSpace(model)
	if modelName == "" {
		modelName = s.resolveModelForProvider(providerType)
	}
	if client, ok := s.createParentProxyLLMClient(providerType, modelName); ok {
		return client, nil
	}
	if config.IsClaudeProviderRef(string(providerType)) {
		opts := s.claudecliOptionsForRef(string(providerType))
		opts.WorkDir = s.resolveSessionWorkDir(nil)
		return claudecli.NewClientWithOptions(modelName, opts), nil
	}
	if providerType == config.ProviderKimiCLI {
		return kimicli.NewClient(modelName, s.resolveSessionWorkDir(nil)), nil
	}
	if providerType == config.ProviderCursor {
		return cursorcli.NewClientWithOptions(modelName, s.cursorcliOptions(
			s.resolveSessionWorkDir(nil),
			firstNonEmpty(strings.TrimSpace(provider.APIKey), s.apiKeyFromEnv(providerType)),
		)), nil
	}
	if s.config.IsAntigravityRef(string(providerType)) {
		return s.newAntigravityClient(modelName, s.resolveSessionWorkDir(nil)), nil
	}
	if providerType == config.ProviderChromeNano {
		return chromenano.NewClient(chromeNanoTransport{bridge: s.chromeExtensionBridge}, modelName), nil
	}

	apiKey := strings.TrimSpace(provider.APIKey)
	oauthBacked := false
	if providerType == config.ProviderOpenAICodex && apiKey == "" && s.syncOpenAICodexOAuthFromCache() {
		provider = s.config.Providers[string(providerType)]
	}
	if apiKey == "" && s.providerSupportsOAuth(providerType) && provider.OAuth != nil {
		apiKey = strings.TrimSpace(provider.OAuth.AccessToken)
		oauthBacked = apiKey != ""
	}
	if apiKey == "" {
		apiKey = s.apiKeyFromEnv(providerType)
	}
	if providerType == config.ProviderOpenCodeZen && apiKey == "" {
		apiKey = "public"
	}
	if providerType == config.ProviderA2gent && apiKey == "" {
		apiKey = s.a2gentRegistryAPIKey(baseURL)
	}

	if def.RequiresKey && apiKey == "" {
		return nil, fmt.Errorf("%s requires an API key (configure provider API key or set %s)", def.DisplayName, s.apiKeyEnvName(providerType))
	}

	switch providerType {
	case config.ProviderJev:
		return jev.NewClient(apiKey, modelName, jev.NormalizeBaseURL(baseURL)), nil
	case config.ProviderGoogle:

		baseURL = normalizeOpenAIBaseURL(baseURL)
		return gemini.NewClient(apiKey, modelName, baseURL), nil
	case config.ProviderA2gent, config.ProviderLMStudio, config.ProviderOpenRouter, config.ProviderOpenCodeZen, config.ProviderGrok, config.ProviderMeta, config.ProviderSubQ:

		baseURL = normalizeOpenAIBaseURL(baseURL)
		return lmstudio.NewClient(apiKey, modelName, baseURL), nil
	case config.ProviderOpenAI:
		return openaicodex.NewClientWithOptions(apiKey, modelName, baseURL, openaicodex.Options{
			PublicAPI:            true,
			PromptCacheRetention: provider.PromptCacheRetention,
			PromptCacheKey:       provider.PromptCacheKey,
			ReasoningEffort:      provider.ReasoningEffort,
			TextVerbosity:        provider.TextVerbosity,
			ServiceTier:          provider.ServiceTier,
			MaxTokens:            provider.MaxTokens,
			StatefulResponses:    provider.StatefulResponses != nil && *provider.StatefulResponses,
		}), nil
	case config.ProviderOpenAICodex:
		options := openaicodex.Options{
			PromptCacheKey:    provider.PromptCacheKey,
			ReasoningEffort:   provider.ReasoningEffort,
			TextVerbosity:     provider.TextVerbosity,
			ServiceTier:       provider.ServiceTier,
			MaxTokens:         provider.MaxTokens,
			StatefulResponses: s.providerStatefulResponsesForConfig(providerType, provider.StatefulResponses),
		}
		if oauthBacked {
			options.AccessTokenProvider = func() string {
				if !s.syncOpenAICodexOAuthFromCache() {
					return ""
				}
				provider := s.config.Providers[string(config.ProviderOpenAICodex)]
				if provider.OAuth == nil {
					return ""
				}
				return strings.TrimSpace(provider.OAuth.AccessToken)
			}
		}
		return openaicodex.NewClientWithOptions(apiKey, modelName, baseURL, options), nil
	default:
		return anthropic.NewClientWithBaseURL(apiKey, modelName, baseURL), nil
	}
}

func (s *Server) createFallbackChainClient(providerRef config.ProviderType, sess *session.Session) (llm.Client, error) {
	chain, err := s.fallbackNodesForSession(providerRef, sess)
	if err != nil {
		return nil, err
	}

	nodes := make([]fallback.Node, 0, len(chain))
	for _, node := range chain {
		ptype := config.ProviderType(node.Provider)
		model := strings.TrimSpace(node.Model)
		client, err := s.createBaseLLMClientForSession(ptype, model, sess)
		if err != nil {
			return nil, fmt.Errorf("fallback node %s/%s is not available: %w", node.Provider, model, err)
		}
		nodes = append(nodes, fallback.Node{
			Name:            node.Provider,
			Model:           model,
			ReasoningEffort: node.ReasoningEffort,
			Client:          client,
		})
	}
	retries := s.config.LLMRetries
	start := sessionFallbackStartIndex(sess, providerRef)
	opts := []fallback.ClientOption{
		fallback.WithMaxRetries(retries),
		fallback.WithStartIndex(start),
	}
	if skipper := s.fallbackNodeUsageSkipper(); skipper != nil {
		opts = append(opts, fallback.WithNodeSkipper(skipper))
	}
	return fallback.NewClient(nodes, opts...), nil
}

// fallbackNodeUsageSkipper adapts the shared usage policy to the chain client.
func (s *Server) fallbackNodeUsageSkipper() fallback.NodeSkipFunc {
	if s == nil {
		return nil
	}
	return s.fallbackNodeUsageSkip
}

// fallbackNodeUsageSkip reports why a single node cannot serve a request right now.
// Used both as the in-request skipper and by the run preflight so the two agree.
func (s *Server) fallbackNodeUsageSkip(ctx context.Context, node fallback.Node) (bool, string) {
	provider := config.NormalizeProviderRef(node.Name)
	if provider == "" {
		return false, ""
	}
	usage := s.providerUsageStatus(ctx, config.ProviderType(provider))
	now := time.Now()
	if reached, detail := providerUsageLimitReached(usage, now); reached {
		return true, detail
	}
	return providerUsageBelowMinBalance(usage, s.config.Providers[provider].EffectiveMinBalancePercent(), now)
}

func (s *Server) createParentProxyLLMClient(providerType config.ProviderType, modelName string) (llm.Client, bool) {
	if config.IsClassifierProvider(string(providerType)) || s.useLocalHostLLM(string(providerType)) {
		// Classifiers are not OpenAI-compatible; host Claude needs the child's
		// session-local MCP bridge, including when selected by a fallback chain.
		return nil, false
	}
	parentProxyURL := strings.TrimSpace(os.Getenv("A2GENT_PARENT_PROXY_URL"))
	if parentProxyURL == "" {
		return nil, false
	}
	// WHY: Docker sub-agents inherit the parent host's provider through Brute's
	// OpenAI-compatible proxy. Host-only providers such as Claude CLI must run on
	// the parent machine, not inside the child container where the CLI is absent.
	proxyBaseURL := normalizeOpenAIBaseURL(strings.TrimRight(parentProxyURL, "/") + "/providers/" + string(providerType))
	proxyAPIKey := strings.TrimSpace(os.Getenv("A2GENT_PARENT_PROXY_KEY"))
	if proxyAPIKey == "" {
		proxyAPIKey = "a2gent-proxy"
	}
	client := lmstudio.NewClient(proxyAPIKey, modelName, proxyBaseURL)
	client.ErrorLabel = string(providerType) + " (via parent proxy)"
	s.configureParentMCPRelay(client, parentProxyURL)
	return client, true
}

func (s *Server) parentProxyAvailable() bool {
	return strings.TrimSpace(os.Getenv("A2GENT_PARENT_PROXY_URL")) != ""
}

func normalizeOpenAIBaseURL(raw string) string {
	baseURL := strings.TrimRight(strings.TrimSpace(raw), "/")
	switch {
	case strings.HasSuffix(baseURL, "/models"):
		baseURL = strings.TrimSuffix(baseURL, "/models")
	case strings.HasSuffix(baseURL, "/chat/completions"):
		baseURL = strings.TrimSuffix(baseURL, "/chat/completions")
	}
	return strings.TrimSpace(baseURL)
}

func (s *Server) apiKeyFromEnv(providerType config.ProviderType) string {
	envKey := s.apiKeyEnvName(providerType)
	if envKey != "" {
		if value := strings.TrimSpace(os.Getenv(envKey)); value != "" {
			return value
		}
	}
	if providerType == config.ProviderGoogle {
		return strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	}
	if providerType == config.ProviderMeta {
		return strings.TrimSpace(os.Getenv("MODEL_API_KEY"))
	}
	return ""
}

func (s *Server) apiKeyEnvName(providerType config.ProviderType) string {
	switch providerType {
	case config.ProviderAnthropic:
		return "ANTHROPIC_API_KEY"
	case config.ProviderCursor:
		return "CURSOR_API_KEY"
	case config.ProviderKimi:
		return "KIMI_API_KEY"
	case config.ProviderA2gent:
		return "A2GENT_API_KEY"
	case config.ProviderOpenRouter:
		return "OPENROUTER_API_KEY"
	case config.ProviderOpenCodeZen:
		return "OPENCODE_API_KEY"
	case config.ProviderGoogle:
		return "GOOGLE_API_KEY"
	case config.ProviderOpenAI:
		return "OPENAI_API_KEY"
	case config.ProviderOpenAICodex:
		return "OPENAI_API_KEY"
	case config.ProviderGrok:
		return "XAI_API_KEY"
	case config.ProviderMeta:
		return "META_API_KEY"
	case config.ProviderSubQ:
		return "SUBQ_API_KEY"
	case config.ProviderJev:
		return "TYPESAFE_API_KEY"
	default:
		return ""
	}
}

func normalizeFallbackChainNodes(raw []config.FallbackChainNode) []config.FallbackChainNode {
	chain := make([]config.FallbackChainNode, 0, len(raw))
	for _, item := range raw {
		provider := config.NormalizeProviderRef(item.Provider)
		model := strings.TrimSpace(item.Model)
		reasoningEffort := strings.TrimSpace(item.ReasoningEffort)
		if provider == "" || model == "" {
			continue
		}
		chain = append(chain, config.FallbackChainNode{Provider: provider, Model: model, ReasoningEffort: reasoningEffort})
	}
	return chain
}

func legacyProvidersToFallbackNodes(raw []string, resolveModel func(config.ProviderType) string) []config.FallbackChainNode {
	nodes := make([]config.FallbackChainNode, 0, len(raw))
	for _, provider := range raw {
		normalizedProvider := config.NormalizeProviderRef(provider)
		if normalizedProvider == "" {
			continue
		}
		model := strings.TrimSpace(resolveModel(config.ProviderType(normalizedProvider)))
		if model == "" {
			continue
		}
		nodes = append(nodes, config.FallbackChainNode{Provider: normalizedProvider, Model: model})
	}
	return nodes
}

func (s *Server) normalizeAndValidateFallbackChain(raw []config.FallbackChainNode) ([]config.FallbackChainNode, error) {
	chain := normalizeFallbackChainNodes(raw)
	if len(chain) == 0 {
		return nil, fmt.Errorf("fallback chain must contain at least one model node")
	}

	seen := make(map[string]struct{}, len(chain))
	for _, node := range chain {
		key := node.Provider + "::" + node.Model
		if _, ok := seen[key]; ok {
			return nil, fmt.Errorf("fallback chain nodes must not repeat: %s/%s", node.Provider, node.Model)
		}
		seen[key] = struct{}{}

		ptype := config.ProviderType(node.Provider)
		if ptype == config.ProviderFallback {
			return nil, fmt.Errorf("fallback chain cannot include fallback_chain itself")
		}
		if config.IsClassifierProvider(node.Provider) {
			return nil, fmt.Errorf("fallback chain cannot include classifier provider %s", node.Provider)
		}
		if config.IsHelperOnlyProvider(node.Provider) {
			return nil, fmt.Errorf("fallback chain cannot include helper-only provider %s", node.Provider)
		}
		def := config.GetProviderDefinitionForRef(node.Provider)
		if def == nil {
			return nil, fmt.Errorf("unsupported provider in fallback chain: %s", node.Provider)
		}
		if !s.providerConfiguredForUse(ptype) {
			return nil, fmt.Errorf("provider %s is not configured or missing required credentials", node.Provider)
		}
	}
	return chain, nil
}

func (s *Server) fallbackChainIsConfigured(chain []config.FallbackChainNode) bool {
	if len(chain) == 0 {
		return false
	}
	validated, err := s.normalizeAndValidateFallbackChain(chain)
	return err == nil && len(validated) >= 1
}

// normalizeAndValidateFallbackEffortChains drops empty variants so an aggregate without
// splits stores no effort_chains at all.
func (s *Server) normalizeAndValidateFallbackEffortChains(raw map[string][]config.FallbackChainNode) (map[string][]config.FallbackChainNode, error) {
	chains := make(map[string][]config.FallbackChainNode, len(raw))
	for effort, nodes := range raw {
		normalized, err := config.NormalizeSessionTaskEffort(effort)
		if err != nil || normalized == "" {
			return nil, fmt.Errorf("invalid fallback effort %q: expected low, medium or high", effort)
		}
		if len(nodes) == 0 {
			continue
		}
		chain, err := s.normalizeAndValidateFallbackChain(nodes)
		if err != nil {
			return nil, fmt.Errorf("%s effort chain: %w", normalized, err)
		}
		chains[normalized] = chain
	}
	if len(chains) == 0 {
		return nil, nil
	}
	return chains, nil
}

func (s *Server) fallbackNodesForProvider(providerRef config.ProviderType) ([]config.FallbackChainNode, error) {
	return s.fallbackNodesForSession(providerRef, nil)
}

// fallbackNodesForSession picks the chain variant matching the session task effort.
func (s *Server) fallbackNodesForSession(providerRef config.ProviderType, sess *session.Session) ([]config.FallbackChainNode, error) {
	raw, proxied, err := s.rawFallbackNodesForProvider(providerRef, sessionTaskEffort(sess))
	if err != nil || proxied {
		return nil, err
	}
	return s.normalizeAndValidateFallbackChain(raw)
}

func (s *Server) rawFallbackNodesForProvider(providerRef config.ProviderType, taskEffort string) ([]config.FallbackChainNode, bool, error) {
	ref := config.NormalizeProviderRef(string(providerRef))
	if ref == string(config.ProviderFallback) {
		provider := s.config.Providers[string(config.ProviderFallback)]
		if len(provider.FallbackChainNodes) > 0 {
			return provider.FallbackChainNodes, false, nil
		}
		return legacyProvidersToFallbackNodes(provider.FallbackChain, s.resolveModelForProvider), false, nil
	}
	if config.IsFallbackAggregateRef(ref) {
		if s.parentProxyAvailable() && !s.useLocalHostLLM(ref) {
			return nil, true, nil
		}
		aggregate, _ := s.findFallbackAggregateByRef(ref)
		if aggregate == nil {
			return nil, false, fmt.Errorf("fallback aggregate not found: %s", ref)
		}
		return aggregate.ChainForTaskEffort(taskEffort), false, nil
	}
	return nil, false, fmt.Errorf("provider is not fallback aggregate: %s", ref)
}

func (s *Server) findFallbackAggregateByID(id string) *config.FallbackAggregate {
	normalizedID := config.NormalizeToken(id)
	for i := range s.config.FallbackAggregates {
		if config.NormalizeToken(s.config.FallbackAggregates[i].ID) == normalizedID {
			return &s.config.FallbackAggregates[i]
		}
	}
	return nil
}

func (s *Server) findFallbackAggregateByRef(ref string) (*config.FallbackAggregate, int) {
	id := config.FallbackAggregateIDFromRef(ref)
	if id == "" {
		return nil, -1
	}
	for i := range s.config.FallbackAggregates {
		if config.NormalizeToken(s.config.FallbackAggregates[i].ID) == id {
			return &s.config.FallbackAggregates[i], i
		}
	}
	return nil, -1
}

func (s *Server) providerRefExists(ref string) bool {
	normalized := config.NormalizeProviderRef(ref)
	if config.IsClaudeProviderRef(normalized) {
		if normalized == string(config.ProviderAnthropic) {
			return true
		}
		_, ok := s.config.Providers[normalized]
		return ok
	}
	if config.GetProviderDefinition(config.ProviderType(normalized)) != nil {
		return true
	}
	if config.IsFallbackAggregateRef(normalized) {
		if s.parentProxyAvailable() && !s.useLocalHostLLM(normalized) {
			return true
		}
		aggregate, _ := s.findFallbackAggregateByRef(normalized)
		return aggregate != nil
	}
	return false
}

func (s *Server) validateProviderRefForExecution(ref string) error {
	normalized := config.NormalizeProviderRef(ref)
	if normalized == "" {
		return fmt.Errorf("provider is empty")
	}
	ptype := config.ProviderType(normalized)
	if def := config.GetProviderDefinitionForRef(normalized); def != nil {
		if ptype == config.ProviderFallback {
			_, err := s.fallbackNodesForProvider(ptype)
			return err
		}
		if ptype == config.ProviderAutoRouter {
			provider := s.config.Providers[string(config.ProviderAutoRouter)]
			return s.validateAutoRouterProvider(provider)
		}
		if !s.providerConfiguredForUse(ptype) {
			return fmt.Errorf("provider is not configured")
		}
		return nil
	}
	if config.IsFallbackAggregateRef(normalized) {
		if s.parentProxyAvailable() && !s.useLocalHostLLM(normalized) {
			return nil
		}
		_, err := s.fallbackNodesForProvider(ptype)
		return err
	}
	return fmt.Errorf("provider not found")
}

func (s *Server) providerConfiguredForUse(providerType config.ProviderType) bool {
	ref := config.NormalizeProviderRef(string(providerType))
	if config.IsFallbackAggregateRef(ref) {
		if s.useLocalHostLLM(ref) {
			return s.providerRefExists(ref)
		}
		return s.parentProxyAvailable()
	}
	if config.IsClaudeProviderRef(ref) {
		if s.parentProxyAvailable() && !s.useLocalHostLLM(ref) {
			return true
		}
		opts := s.claudecliOptionsForRef(ref)
		_, err := claudecli.ResolveExecutable(opts.Executable)
		return err == nil
	}

	def := config.GetProviderDefinition(providerType)
	if def == nil || providerType == config.ProviderFallback || providerType == config.ProviderAutoRouter {
		return false
	}
	if s.parentProxyAvailable() {
		return true
	}
	if providerType == config.ProviderChromeNano {
		return s.chromeNanoReady()
	}
	if providerType == config.ProviderKimiCLI {
		return kimicli.IsAvailable()
	}
	if providerType == config.ProviderCursor {
		return cursorcli.IsAvailable()
	}
	if s.config.IsAntigravityRef(ref) {
		return antigravitycli.IsAvailable()
	}
	provider := s.config.Providers[string(providerType)]
	baseURL := strings.TrimSpace(provider.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(def.DefaultURL)
	}
	if baseURL == "" {
		return false
	}
	if !def.RequiresKey {
		return true
	}

	if s.providerSupportsOAuth(providerType) && provider.OAuth != nil && strings.TrimSpace(provider.OAuth.AccessToken) != "" {
		return true
	}
	apiKey := strings.TrimSpace(provider.APIKey)
	if apiKey == "" {
		apiKey = s.apiKeyFromEnv(providerType)
	}
	if apiKey == "" && providerType == config.ProviderA2gent {
		apiKey = s.a2gentRegistryAPIKey(baseURL)
	}
	return apiKey != ""
}

func (s *Server) providerSupportsOAuth(providerType config.ProviderType) bool {
	return providerType == config.ProviderOpenAICodex
}

func (s *Server) adaptProviderErrorMessage(providerType config.ProviderType, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	lowerMsg := strings.ToLower(msg)
	if providerType == config.ProviderOpenAICodex && isOpenAICodexExpiredTokenError(lowerMsg) {
		return fmt.Errorf("%s. Reconnect OpenAI Codex in provider settings: /providers/openai_codex", msg)
	}
	if providerType == config.ProviderOpenAICodex && strings.Contains(lowerMsg, "insufficient_quota") {
		return fmt.Errorf("%s. OpenAI accepted the token, but this account/project has no API quota. Codex login access does not automatically grant paid API credits", msg)
	}
	if providerType == config.ProviderOpenAICodex && strings.Contains(lowerMsg, "usage_not_included") {
		return fmt.Errorf("%s. This ChatGPT account does not include Codex usage. Upgrade the ChatGPT plan for Codex access, then reconnect OAuth", msg)
	}
	if providerType == config.ProviderOpenAICodex && strings.Contains(lowerMsg, "model is not supported when using codex with a chatgpt account") {
		return fmt.Errorf("%s. Select a Codex-compatible model such as gpt-5.6-sol, gpt-5.6-terra, gpt-5.6-luna, or gpt-5.5 in /providers/openai_codex. Use the exact model slug; usage-bucket suffixes such as -medium are not model IDs", msg)
	}
	return err
}

func isOpenAICodexExpiredTokenError(lowerMsg string) bool {
	return strings.Contains(lowerMsg, "token_expired") ||
		(strings.Contains(lowerMsg, "authentication token") && strings.Contains(lowerMsg, "expired")) ||
		(strings.Contains(lowerMsg, "token is expired") && strings.Contains(lowerMsg, "signing in again"))
}
