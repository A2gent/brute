package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/codexauth"
	"github.com/A2gent/brute/internal/config"
	httpserver "github.com/A2gent/brute/internal/http"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/anthropic"
	"github.com/A2gent/brute/internal/llm/autorouter"
	"github.com/A2gent/brute/internal/llm/claudecli"
	"github.com/A2gent/brute/internal/llm/cursorcli"
	"github.com/A2gent/brute/internal/llm/fallback"
	"github.com/A2gent/brute/internal/llm/jev"
	"github.com/A2gent/brute/internal/llm/kimicli"
	"github.com/A2gent/brute/internal/llm/lmstudio"
	"github.com/A2gent/brute/internal/llm/openaicodex"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/runtimeenv"
	"github.com/A2gent/brute/internal/scheduler"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
	"github.com/A2gent/brute/internal/tools/integrationtools"
	"github.com/A2gent/brute/internal/tui"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"
)

var (
	modelFlag    string
	agentFlag    string
	continueFlag string
	verboseFlag  bool
	portFlag     int
)

var restartOnExit atomic.Bool

func main() {
	rootCmd := &cobra.Command{
		Use:   "brute [task]",
		Short: "A2gent - Autonomous AI coding agent",
		Long: `A2gent is a Go-based autonomous AI coding agent that executes tasks in sessions.
Starts both the HTTP API server and the TUI interface simultaneously.`,
		Args: cobra.ArbitraryArgs,
		RunE: runAgentWithServer,
	}

	rootCmd.Flags().StringVarP(&modelFlag, "model", "m", "", "Override default model")
	rootCmd.Flags().StringVarP(&agentFlag, "agent", "a", "build", "Select agent type (build, plan)")
	rootCmd.Flags().StringVarP(&continueFlag, "continue", "c", "", "Resume previous session by ID")
	rootCmd.Flags().BoolVarP(&verboseFlag, "verbose", "v", false, "Verbose output")
	rootCmd.Flags().IntVarP(&portFlag, "port", "p", 5445, "HTTP API server port (5445 = default local app/extension port, 0 = random available port)")

	// Server mode subcommand (HTTP API only, no TUI)
	serverCmd := &cobra.Command{
		Use:   "server",
		Short: "Run HTTP API server only",
		RunE:  runServer,
	}
	serverCmd.Flags().IntVarP(&portFlag, "port", "p", 5445, "HTTP API server port (5445 = default local app/extension port, 0 = random available port)")
	rootCmd.AddCommand(serverCmd)

	// Session management subcommand
	sessionCmd := &cobra.Command{
		Use:   "session",
		Short: "Manage sessions",
	}

	sessionListCmd := &cobra.Command{
		Use:   "list",
		Short: "List all sessions",
		RunE:  listSessions,
	}

	sessionCmd.AddCommand(sessionListCmd, newMigrateImagesCommand())
	rootCmd.AddCommand(sessionCmd)

	// Logs subcommand
	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: "View or tail log files",
		RunE:  viewLogs,
	}
	logsCmd.Flags().BoolP("follow", "f", false, "Follow log output (like tail -f)")
	logsCmd.Flags().IntP("lines", "n", 50, "Number of lines to show")
	rootCmd.AddCommand(logsCmd)

	registerTestProvidersCmd(rootCmd)
	registerMCPStdioBridgeCmd(rootCmd)
	registerSlotCmd(rootCmd)

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if restartOnExit.Load() {
		if err := execSelf(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func runAgentWithServer(cmd *cobra.Command, args []string) error {
	// Load .env files from common locations (ignore errors if not found)
	loadDotEnv()
	llm.UnsetSessionMarks()

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// Initialize logging
	if err := logging.Init(cfg.DataPath); err != nil {
		return fmt.Errorf("failed to initialize logging: %w", err)
	}
	defer logging.Close()

	logging.Info("Starting aagent with HTTP server and TUI")

	restoreStderr, err := redirectTerminalStderr(logging.GetLogPath())
	if err != nil {
		logging.Warn("Stderr stays on the terminal: %v", err)
	} else {
		defer restoreStderr()
	}

	// Override model if specified
	if modelFlag != "" {
		cfg.DefaultModel = modelFlag
	}

	// Initialize storage
	store, err := storage.NewSQLiteStore(cfg.DataPath)
	if err != nil {
		return fmt.Errorf("failed to initialize storage: %w", err)
	}
	defer store.Close()
	applyCustomEnvFromStore(store)
	applyProviderEnvOverrides(cfg)

	// Initialize LLM client based on config
	llmClient, err := initLLMClient(cfg)
	if err != nil {
		// Don't fail - allow user to configure provider via /provider command
		logging.Warn("LLM client initialization failed: %v (use /provider to configure)", err)
		// Create a placeholder client that will be replaced when provider is configured
		llmClient = anthropic.NewClientWithBaseURL("", cfg.DefaultModel, "https://api.kimi.com/coding/v1")
	}

	// Initialize session manager
	sessionManager := session.NewManager(store)

	// Initialize tool manager
	toolManager := tools.NewManager(cfg.WorkDir)
	// Persist speech clips so Telegram/TTS audio remains playable from session history
	// after the short in-memory cache TTL or a server restart.
	clipStore := speechcache.NewPersistent(0, filepath.Join(cfg.DataPath, "speech-clips"))
	integrationtools.Register(toolManager, store, clipStore, sessionManager)

	// Start HTTP server in background
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server := httpserver.NewServer(cfg, llmClient, toolManager, sessionManager, store, clipStore, portFlag)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		logging.Info("Starting HTTP server on port %d", portFlag)
		if err := server.Run(ctx); err != nil && err.Error() != "http: Server closed" {
			logging.Error("HTTP server error: %v", err)
		}
	}()

	// Start scheduler for recurring jobs
	jobScheduler := scheduler.NewScheduler(store, sessionManager, llmClient, toolManager, cfg)
	jobScheduler.SetToolManagerForSessionResolver(server.ToolManagerForSession)
	jobScheduler.SetJobChangeListener(server.NotifyJobChanged)
	jobScheduler.SetJobExecutor(func(ctx context.Context, job *storage.RecurringJob) {
		if _, err := server.ExecuteJob(ctx, job); err != nil {
			logging.Error("Scheduled job %s failed: %v", job.ID, err)
		}
	})
	jobScheduler.Start(ctx)
	defer jobScheduler.Stop()

	// Create or resume session for TUI
	var sess *session.Session
	if continueFlag != "" {
		sess, err = sessionManager.Get(continueFlag)
		if err != nil {
			logging.Error("Failed to resume session %s: %v", continueFlag, err)
			return fmt.Errorf("failed to resume session: %w", err)
		}
		logging.LogSession("resumed", sess.ID, fmt.Sprintf("agent=%s messages=%d", sess.AgentID, len(sess.Messages)))
	} else {
		// Start with an in-memory session to avoid polluting the sessions list
		// before the user actually sends a message in TUI.
		sess = session.New(agentFlag)
		logging.LogSession("initialized", sess.ID, fmt.Sprintf("agent=%s in-memory", agentFlag))
	}

	// Get initial task from args if provided
	var initialTask string
	if len(args) > 0 {
		initialTask = args[0]
		sess.AddUserMessage(initialTask)

		// CLI task counts as first user input, so persist the session now.
		if continueFlag == "" {
			if err := sessionManager.Save(sess); err != nil {
				logging.Error("Failed to persist initial session: %v", err)
				return fmt.Errorf("failed to persist initial session: %w", err)
			}
			logging.LogSession("created", sess.ID, fmt.Sprintf("agent=%s from-cli-task", agentFlag))
		}
	}

	// Create agent config
	ref := config.NormalizeProviderRef(cfg.ActiveProvider)
	provider := cfg.Providers[ref]
	contextWindow := config.ResolveContextWindowForRef(ref, provider, cfg.DefaultModel)
	sessionSettings := config.ResolveProviderSessionSettings(ref, provider)
	if envBoolDefaultMain("AAGENT_CLAUDE_CLI_NO_SESSION_PERSISTENCE", false) {
		sessionSettings.UseProviderSession = false
	}
	agentConfig := agent.Config{
		Name:                    agentFlag,
		Model:                   cfg.DefaultModel,
		MaxSteps:                cfg.MaxSteps,
		Temperature:             cfg.Temperature,
		ContextWindow:           contextWindow,
		UsePreviousResponse:     ref == string(config.ProviderOpenAI) && provider.StatefulResponses != nil && *provider.StatefulResponses,
		UseProviderSession:      sessionSettings.UseProviderSession,
		ProviderSessionIdentity: sessionSettings.ProviderSessionIdentity,
	}

	sessionEvents, unsubscribeSessionEvents := server.SubscribeSessionEvents(sess.ID)
	defer unsubscribeSessionEvents()

	// Create TUI model
	tuiModel := tui.New(
		sess,
		sessionManager,
		agentConfig,
		llmClient,
		toolManager,
		initialTask,
		cfg,
		server.Port(),
		server.PortReady(),
		sessionEvents,
	)

	// Run the TUI
	p := tea.NewProgram(
		tuiModel,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)

	restartRequested := make(chan struct{})
	go func() {
		select {
		case <-server.RestartRequests():
			close(restartRequested)
			p.Quit()
		case <-ctx.Done():
		}
	}()

	if _, err := p.Run(); err != nil {
		return fmt.Errorf("TUI error: %w", err)
	}

	cancel()

	select {
	case <-restartRequested:
		tui.RestartRequested = true
	default:
	}
	// /update or POST /system/update rebuilt the binary on disk; replace this process with it.
	if tui.RestartRequested {
		waitForServerShutdown(serverDone)
		restartOnExit.Store(true)
	}

	return nil
}

func waitForServerShutdown(done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		logging.Warn("HTTP server did not stop in time; restarting anyway")
	}
}

func runServer(cmd *cobra.Command, args []string) error {
	loadDotEnv()
	llm.UnsetSessionMarks()

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// Initialize logging
	if err := logging.Init(cfg.DataPath); err != nil {
		return fmt.Errorf("failed to initialize logging: %w", err)
	}
	defer logging.Close()

	logging.Info("Starting aagent HTTP server")

	// Initialize storage
	store, err := storage.NewSQLiteStore(cfg.DataPath)
	if err != nil {
		return fmt.Errorf("failed to initialize storage: %w", err)
	}
	defer store.Close()
	applyCustomEnvFromStore(store)
	applyProviderEnvOverrides(cfg)

	// Initialize LLM client. Do not fail server startup if credentials are not configured yet.
	llmClient, err := initLLMClient(cfg)
	if err != nil {
		logging.Warn("LLM client initialization failed: %v (configure provider/API key via UI or settings)", err)
		// Placeholder client to keep API server available for post-startup configuration.
		llmClient = anthropic.NewClientWithBaseURL("", cfg.DefaultModel, "https://api.kimi.com/coding/v1")
	}

	// Initialize session manager
	sessionManager := session.NewManager(store)

	// Initialize tool manager
	toolManager := tools.NewManager(cfg.WorkDir)
	// Persist speech clips so Telegram/TTS audio remains playable from session history
	// after the short in-memory cache TTL or a server restart.
	clipStore := speechcache.NewPersistent(0, filepath.Join(cfg.DataPath, "speech-clips"))
	integrationtools.Register(toolManager, store, clipStore, sessionManager)

	// Create HTTP server
	server := httpserver.NewServer(cfg, llmClient, toolManager, sessionManager, store, clipStore, portFlag)
	server.EnableHTTPAccessLog(os.Stdout)

	// Setup graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	go func() {
		select {
		case <-sigChan:
			logging.Info("Received shutdown signal")
		case <-server.RestartRequests():
			restartOnExit.Store(true)
		}
		cancel()
	}()
	httpserver.WatchHostParent(ctx, cancel)

	// Child runtimes keep jobs in the parent, which schedules them; a scheduler
	// here would run loops that Caesar cannot see.
	if !storage.IsChildRuntime() {
		jobScheduler := scheduler.NewScheduler(store, sessionManager, llmClient, toolManager, cfg)
		jobScheduler.SetToolManagerForSessionResolver(server.ToolManagerForSession)
		jobScheduler.SetJobChangeListener(server.NotifyJobChanged)
		jobScheduler.SetJobExecutor(func(ctx context.Context, job *storage.RecurringJob) {
			if _, err := server.ExecuteJob(ctx, job); err != nil {
				logging.Error("Scheduled job %s failed: %v", job.ID, err)
			}
		})
		jobScheduler.Start(ctx)
		defer jobScheduler.Stop()
	}

	// Run server
	if err := server.Run(ctx); err != nil && err.Error() != "http: Server closed" {
		return fmt.Errorf("server error: %w", err)
	}

	return nil
}

func applyCustomEnvFromStore(store storage.Store) {
	customStore, ok := store.(storage.CustomEnvStore)
	if !ok {
		return
	}
	customEnv, err := customStore.GetCustomEnv()
	if err != nil {
		logging.Warn("Failed to load persisted custom env: %v", err)
		return
	}
	runtimeenv.MergeCustomEnv(customEnv)
}

func applyProviderEnvOverrides(cfg *config.Config) {
	if cfg == nil {
		return
	}
	lmStudioURL := strings.TrimSpace(os.Getenv("LM_STUDIO_BASE_URL"))
	if lmStudioURL == "" {
		lmStudioURL = strings.TrimSpace(os.Getenv("LMSTUDIO_BASE_URL"))
	}
	if lmStudioURL != "" {
		provider := cfg.Providers[string(config.ProviderLMStudio)]
		provider.Name = string(config.ProviderLMStudio)
		provider.BaseURL = lmStudioURL
		cfg.Providers[string(config.ProviderLMStudio)] = provider
	}
}

func viewLogs(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	follow, _ := cmd.Flags().GetBool("follow")
	lines, _ := cmd.Flags().GetInt("lines")

	logDir := cfg.DataPath + "/logs"

	// Find the most recent log file
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return fmt.Errorf("failed to read log directory: %w", err)
	}

	if len(entries) == 0 {
		fmt.Println("No log files found")
		return nil
	}

	// Get the most recent log file
	var latestLog string
	for _, entry := range entries {
		if !entry.IsDir() {
			latestLog = logDir + "/" + entry.Name()
		}
	}

	if latestLog == "" {
		fmt.Println("No log files found")
		return nil
	}

	fmt.Printf("Log file: %s\n\n", latestLog)

	if follow {
		// Use tail -f
		tailCmd := fmt.Sprintf("tail -f -n %d %s", lines, latestLog)
		fmt.Printf("Running: %s\n", tailCmd)
		fmt.Println("Press Ctrl+C to stop")
		return execCommand("tail", "-f", "-n", fmt.Sprintf("%d", lines), latestLog)
	}

	// Just show last N lines
	return execCommand("tail", "-n", fmt.Sprintf("%d", lines), latestLog)
}

func execCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func listSessions(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	store, err := storage.NewSQLiteStore(cfg.DataPath)
	if err != nil {
		return fmt.Errorf("failed to initialize storage: %w", err)
	}
	defer store.Close()

	sessions, err := store.ListSessions()
	if err != nil {
		return fmt.Errorf("failed to list sessions: %w", err)
	}

	if len(sessions) == 0 {
		fmt.Println("No sessions found")
		return nil
	}

	fmt.Printf("%-8s  %-20s  %-10s  %-30s\n", "ID", "Created", "Status", "Title")
	fmt.Println(strings.Repeat("-", 80))
	for _, s := range sessions {
		title := s.Title
		if title == "" {
			title = "(no title)"
		}
		if len(title) > 30 {
			title = title[:27] + "..."
		}
		fmt.Printf("%-8s  %-20s  %-10s  %-30s\n", s.ID[:8], s.CreatedAt.Format("2006-01-02 15:04:05"), s.Status, title)
	}

	return nil
}

// initLLMClient initializes the LLM client based on config and environment
func initLLMClient(cfg *config.Config) (llm.Client, error) {
	resolveEnvKeys := func(providerType config.ProviderType) []string {
		switch providerType {
		case config.ProviderKimi:
			return []string{"KIMI_API_KEY"}
		case config.ProviderAnthropic:
			return []string{"ANTHROPIC_API_KEY"}
		case config.ProviderA2gent:
			return []string{"A2GENT_API_KEY"}
		case config.ProviderOpenRouter:
			return []string{"OPENROUTER_API_KEY"}
		case config.ProviderGoogle:
			return []string{"GOOGLE_API_KEY", "GEMINI_API_KEY"}
		case config.ProviderOpenAI:
			return []string{"OPENAI_API_KEY"}
		case config.ProviderOpenAICodex:
			return []string{"OPENAI_API_KEY"}
		case config.ProviderGrok:
			return []string{"XAI_API_KEY"}
		case config.ProviderMeta:
			// Meta's docs export MODEL_API_KEY; META_API_KEY matches the other provider env names.
			return []string{"META_API_KEY", "MODEL_API_KEY"}
		case config.ProviderSubQ:
			return []string{"SUBQ_API_KEY"}
		case config.ProviderDeepSeek:
			return []string{"DEEPSEEK_API_KEY"}
		case config.ProviderOMLX:
			return []string{"OMLX_API_KEY"}
		case config.ProviderJev:
			return []string{"TYPESAFE_API_KEY"}
		default:
			return nil
		}
	}

	createDirectClient := func(providerType config.ProviderType, modelOverride string) (llm.Client, string, error) {
		ref := config.NormalizeProviderRef(string(providerType))
		providerDef := config.GetProviderDefinitionForRef(ref)
		if providerDef == nil || providerType == config.ProviderFallback || providerType == config.ProviderAutoRouter {
			return nil, "", fmt.Errorf("unsupported provider: %s", providerType)
		}

		provider := cfg.Providers[ref]
		apiKey := strings.TrimSpace(provider.APIKey)
		oauthBacked := false
		if apiKey == "" && providerType == config.ProviderOpenAICodex {
			if oauth, _, err := codexauth.Load(""); err == nil && oauth != nil {
				provider.OAuth = oauth
				cfg.Providers[string(providerType)] = provider
			}
		}
		if apiKey == "" && providerType == config.ProviderOpenAICodex && provider.OAuth != nil {
			apiKey = strings.TrimSpace(provider.OAuth.AccessToken)
			oauthBacked = apiKey != ""
		}
		if apiKey == "" {
			for _, envKey := range resolveEnvKeys(providerType) {
				apiKey = strings.TrimSpace(os.Getenv(envKey))
				if apiKey != "" {
					break
				}
			}
		}

		baseURL := strings.TrimSpace(provider.BaseURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(providerDef.DefaultURL)
		}
		envURLKeys := []string{strings.ToUpper(string(providerType)) + "_BASE_URL"}
		if providerType == config.ProviderLMStudio {
			// Accept both legacy and explicit snake_case key for LM Studio.
			envURLKeys = append([]string{"LM_STUDIO_BASE_URL"}, envURLKeys...)
		}
		for _, key := range envURLKeys {
			if envURL := strings.TrimSpace(os.Getenv(key)); envURL != "" {
				baseURL = envURL
				break
			}
		}
		if envURL := strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")); envURL != "" && (providerType == config.ProviderKimi || providerType == config.ProviderAnthropic) {
			baseURL = envURL
		}
		if providerType == config.ProviderOpenAICodex {
			lower := strings.ToLower(strings.TrimSpace(baseURL))
			if lower == "" || strings.Contains(lower, "api.openai.com") {
				baseURL = strings.TrimSpace(providerDef.DefaultURL)
			}
		}

		model := strings.TrimSpace(modelOverride)
		if model == "" {
			model = strings.TrimSpace(provider.Model)
		}
		if model == "" {
			model = strings.TrimSpace(providerDef.DefaultModel)
		}
		if model == "" {
			model = strings.TrimSpace(cfg.DefaultModel)
		}

		if providerDef.RequiresKey && apiKey == "" {
			envKeys := resolveEnvKeys(providerType)
			if len(envKeys) == 0 {
				return nil, "", fmt.Errorf("API key required for %s", providerDef.DisplayName)
			}
			return nil, "", fmt.Errorf("API key required for %s (set %s or use /provider)", providerDef.DisplayName, strings.Join(envKeys, " or "))
		}

		logging.Info("Using LLM provider: %s API: %s model=%s", providerType, baseURL, model)
		if config.IsClaudeProviderRef(ref) {
			return claudecli.NewClientWithOptions(model, claudecliOptionsFromConfig(ref, cfg)), model, nil
		}
		switch providerType {
		case config.ProviderJev:
			return jev.NewClient(apiKey, model, jev.NormalizeBaseURL(baseURL)), model, nil
		case config.ProviderKimiCLI:
			return kimicli.NewClient(model, cfg.WorkDir), model, nil
		case config.ProviderCursor:
			return cursorcli.NewClientWithOptions(model, cursorcli.Options{WorkDir: cfg.WorkDir, APIKey: apiKey}), model, nil
		case config.ProviderOMLX:
			client := lmstudio.NewClient(apiKey, model, lmstudio.NormalizeOMLXBaseURL(baseURL))
			client.ErrorLabel = "oMLX"
			return client, model, nil
		case config.ProviderA2gent, config.ProviderLMStudio, config.ProviderOpenRouter, config.ProviderGoogle, config.ProviderOpenCodeZen, config.ProviderGrok, config.ProviderMeta, config.ProviderSubQ, config.ProviderDeepSeek:
			return lmstudio.NewClient(apiKey, model, baseURL), model, nil
		case config.ProviderOpenAI:
			return openaicodex.NewClientWithOptions(apiKey, model, baseURL, openaicodex.Options{
				PublicAPI:            true,
				PromptCacheRetention: provider.PromptCacheRetention,
				PromptCacheKey:       provider.PromptCacheKey,
				ReasoningEffort:      provider.ReasoningEffort,
				TextVerbosity:        provider.TextVerbosity,
				ServiceTier:          provider.ServiceTier,
				MaxTokens:            provider.MaxTokens,
				StatefulResponses:    provider.StatefulResponses != nil && *provider.StatefulResponses,
			}), model, nil
		case config.ProviderOpenAICodex:
			options := openaicodex.Options{
				PromptCacheKey:    provider.PromptCacheKey,
				ReasoningEffort:   provider.ReasoningEffort,
				TextVerbosity:     provider.TextVerbosity,
				ServiceTier:       provider.ServiceTier,
				MaxTokens:         provider.MaxTokens,
				StatefulResponses: false,
			}
			if oauthBacked {
				options.AccessTokenProvider = func() string {
					oauth, _, err := codexauth.Load("")
					if err != nil || oauth == nil {
						return ""
					}
					return strings.TrimSpace(oauth.AccessToken)
				}
			}
			return openaicodex.NewClientWithOptions(apiKey, model, baseURL, options), model, nil
		default:
			return anthropic.NewClientWithBaseURL(apiKey, model, baseURL), model, nil
		}
	}

	createClientForProvider := func(providerRef string, modelOverride string) (llm.Client, string, error) {
		normalizedRef := config.NormalizeProviderRef(providerRef)
		if normalizedRef == "" {
			return nil, "", fmt.Errorf("provider reference is empty")
		}
		providerType := config.ProviderType(normalizedRef)
		if providerType == config.ProviderAutoRouter {
			return nil, "", fmt.Errorf("automatic_router cannot be used as a nested provider target")
		}
		if normalizedRef == string(config.ProviderFallback) || config.IsFallbackAggregateRef(normalizedRef) {
			var chain []config.FallbackChainNode
			if normalizedRef == string(config.ProviderFallback) {
				fallbackCfg := cfg.Providers[string(config.ProviderFallback)]
				chain = fallbackCfg.FallbackChainNodes
				if len(chain) == 0 {
					for _, raw := range fallbackCfg.FallbackChain {
						nodeType := config.ProviderType(config.NormalizeProviderRef(raw))
						if nodeType == "" || nodeType == config.ProviderFallback {
							continue
						}
						model := strings.TrimSpace(cfg.Providers[string(nodeType)].Model)
						if model == "" {
							if def := config.GetProviderDefinitionForRef(string(nodeType)); def != nil {
								model = strings.TrimSpace(def.DefaultModel)
							}
						}
						if model == "" {
							model = strings.TrimSpace(cfg.DefaultModel)
						}
						if model == "" {
							continue
						}
						chain = append(chain, config.FallbackChainNode{Provider: string(nodeType), Model: model})
					}
				}
			} else {
				id := config.FallbackAggregateIDFromRef(normalizedRef)
				for _, aggregate := range cfg.FallbackAggregates {
					if config.NormalizeToken(aggregate.ID) == id {
						chain = aggregate.Chain
						break
					}
				}
			}

			nodes := make([]fallback.Node, 0, len(chain))
			seen := make(map[string]struct{}, len(chain))
			for _, rawNode := range chain {
				nodeType := config.ProviderType(config.NormalizeProviderRef(rawNode.Provider))
				model := strings.TrimSpace(rawNode.Model)
				if nodeType == "" || nodeType == config.ProviderFallback || model == "" {
					continue
				}
				seenKey := string(nodeType) + "::" + model
				if _, exists := seen[seenKey]; exists {
					continue
				}
				seen[seenKey] = struct{}{}
				client, _, err := createDirectClient(nodeType, model)
				if err != nil {
					return nil, "", fmt.Errorf("fallback node %s/%s is not available: %w", nodeType, model, err)
				}
				nodes = append(nodes, fallback.Node{
					Name:   string(nodeType),
					Model:  model,
					Client: client,
				})
			}
			if len(nodes) == 0 {
				return nil, "", fmt.Errorf("%s requires at least one valid fallback model node", normalizedRef)
			}
			return fallback.NewClient(nodes), "", nil
		}

		return createDirectClient(providerType, modelOverride)
	}

	providerRef := config.NormalizeProviderRef(cfg.ActiveProvider)
	if providerRef == string(config.ProviderAutoRouter) {
		return autorouter.New(cfg, createClientForProvider), nil
	}
	client, _, err := createClientForProvider(providerRef, "")
	return client, err
}

func claudecliOptionsFromConfig(ref string, cfg *config.Config) claudecli.Options {
	normalized := config.NormalizeProviderRef(ref)
	if normalized == "" {
		normalized = string(config.ProviderAnthropic)
	}
	provider := cfg.Providers[normalized]
	paths := config.ResolveClaudeProviderPaths(provider)
	env := config.BuildClaudeCLIEnvironment(provider, runtime.GOOS)
	sessionSettings := config.ResolveProviderSessionSettings(normalized, provider)
	noSessionPersistence := envBoolDefaultMain("AAGENT_CLAUDE_CLI_NO_SESSION_PERSISTENCE", false) || !sessionSettings.UseProviderSession
	return claudecli.Options{
		Executable:           paths.BinaryPath,
		WorkDir:              cfg.WorkDir,
		ConfigDir:            paths.ConfigDir,
		HomePath:             paths.HomePath,
		Environment:          env,
		Identity:             sessionSettings.ProviderSessionIdentity,
		NoSessionPersistence: noSessionPersistence,
		PermissionMode:       strings.TrimSpace(os.Getenv("AAGENT_CLAUDE_CLI_PERMISSION_MODE")),
		MaxBudgetUSD:         strings.TrimSpace(os.Getenv("AAGENT_CLAUDE_CLI_MAX_BUDGET_USD")),
	}
}

func envBoolDefaultMain(key string, fallback bool) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
