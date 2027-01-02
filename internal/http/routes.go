// routes.go keeps route wiring separate from handler implementations while preserving
// the original registration order, which is important for chi route matching behavior.
package http

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
)

// setupRoutes configures all API routes.
func (s *Server) setupRoutes() {
	r := chi.NewRouter()

	// Middleware. The access logger is disabled by default so TUI mode remains clean;
	// HTTP-only/server mode enables it explicitly before Run.
	r.Use(s.httpAccessLogMiddleware)
	r.Use(middleware.Recoverer)
	// WHY: Session events and browser preview frames are long-lived SSE
	// streams. The default request timeout is sized for agent runs, not catalog
	// subscriptions that must stay open while Caesar is on the sessions page.
	r.Use(timeoutExceptEventStreams)
	// WHY: /sessions lists are hundreds of KB of repetitive JSON. Only JSON is
	// compressed; SSE and NDJSON streams must flush each event unbuffered.
	r.Use(middleware.Compress(5, "application/json"))

	// CORS configuration - allow all origins for flexibility
	allowedOrigins := s.config.EffectiveCORSAllowedOrigins()
	allowCredentials := true
	for _, origin := range allowedOrigins {
		if strings.TrimSpace(origin) == "*" {
			allowCredentials = false // Must be false when wildcard origin is allowed.
			break
		}
	}
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "Last-Event-ID"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: allowCredentials,
		MaxAge:           300,
	}))

	// Health check
	r.Get("/health", s.handleHealth)

	// A2A Agent Card (Well-Known URI per A2A spec)
	r.Get("/.well-known/agent-card.json", s.handleAgentCard)

	s.registerSystemRoutes(r)
	s.registerA2ARoutes(r)
	s.registerSettingsRoutes(r)
	s.registerWebsiteCredentialRoutes(r)
	s.registerLLMProxyRoutes(r)
	s.registerProviderRoutes(r)
	s.registerIntegrationRoutes(r)
	s.registerMCPRoutes(r)
	s.registerSpeechRoutes(r)
	s.registerMeetingRoutes(r)
	s.registerAssetRoutes(r)
	s.registerDeviceRoutes(r)
	s.registerBrowserChromeRoutes(r)
	s.registerBrowserActRoutes(r)
	s.registerBrowserExtensionRoutes(r)
	s.registerVNCRoutes(r)
	s.registerSessionRoutes(r)
	s.registerSessionTemplateRoutes(r)
	s.registerProjectRoutes(r)
	s.registerJobRoutes(r)
	s.registerMindRoutes(r)
	s.registerSubAgentRoutes(r)
	s.registerToolRoutes(r)
	s.registerSkillRoutes(r)

	s.router = r
}

func timeoutExceptEventStreams(next http.Handler) http.Handler {
	timeout := middleware.Timeout(serverRequestTimeout())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/events") || r.URL.Path == "/browser-chrome/preview/frames" || r.URL.Path == "/browser-extension/ws" || r.URL.Path == "/vnc/ws") {
			next.ServeHTTP(w, r)
			return
		}
		timeout(next).ServeHTTP(w, r)
	})
}

func serverRequestTimeout() time.Duration {
	timeout := dockerDelegationTaskTimeout() + time.Minute
	if timeout < 5*time.Minute {
		return 5 * time.Minute
	}
	return timeout
}

func (s *Server) registerSystemRoutes(r chi.Router) {
	// System maintenance endpoints used by Caesar's Agents maintenance panel.
	r.Route("/system", func(r chi.Router) {
		r.Post("/rebuild", s.handleRebuildBrute)
		r.Post("/rebuild-with-docker-image", s.handleRebuildBruteAndDockerImage)
		r.Post("/sub-agent-containers/restart", s.handleRestartRunningSubAgentContainers)
		r.Get("/reload-readiness", s.handleReloadReadiness)
		r.Get("/version", s.handleSystemVersion)
		r.Get("/resources", s.handleSystemResources)
		r.Get("/disk-usage", s.handleDiskUsage)
		r.Post("/disk-usage/scan", s.handleDiskUsageScan)
		r.Post("/update", s.handleSystemUpdate)
		r.Get("/autostart", s.handleGetAutostart)
		r.Put("/autostart", s.handleUpdateAutostart)
	})
}

func (s *Server) registerA2ARoutes(r chi.Router) {
	// A2A outbound chat (local session -> remote agent via tunnel).
	r.Route("/a2a", func(r chi.Router) {
		r.Post("/messages/send", s.handleA2AMessageSend)
		r.Post("/messages/send/stream", s.handleA2AMessageSendStream)
		r.Post("/outbound/sessions", s.handleCreateA2AOutboundSession)
		r.Post("/outbound/sessions/{sessionID}/chat", s.handleA2AOutboundChat)
		r.Post("/outbound/sessions/{sessionID}/chat/stream", s.handleA2AOutboundChatStream)
	})
}

func (s *Server) registerSettingsRoutes(r chi.Router) {
	// App settings (tokens/secrets/runtime options)
	r.Get("/settings", s.handleGetSettings)
	r.Put("/settings", s.handleUpdateSettings)
	r.Get("/agent-devices", s.handleGetAgentDevices)
	r.Put("/agent-devices", s.handlePutAgentDevices)
	r.Post("/settings/instruction-estimate", s.handleEstimateInstructionPrompt)
	r.Get("/concurrency", s.handleGetConcurrency)
	r.Put("/concurrency", s.handleUpdateConcurrency)
	s.registerCloudSyncRoutes(r)
}

func (s *Server) registerLLMProxyRoutes(r chi.Router) {
	// OpenAI-compatible proxy to this agent's configured providers.
	r.Route("/v1", func(r chi.Router) {
		r.Get("/mcp-relay", s.handleMCPRelay)
		r.Get("/models", s.handleLLMProxyModels)
		r.Post("/chat/completions", s.handleLLMProxyChatCompletions)
		r.Get("/providers/{providerRef}/models", s.handleLLMProxyProviderModels)
		r.Get("/providers/{providerRef}/credits", s.handleLLMProxyProviderCredits)
		r.Post("/providers/{providerRef}/chat/completions", s.handleLLMProxyProviderChatCompletions)
	})
}

func (s *Server) registerProviderRoutes(r chi.Router) {
	r.Route("/routers", func(r chi.Router) {
		r.Get("/", s.handleListRouters)
		r.Post("/", s.handleCreateRouter)
		r.Put("/{routerID}", s.handleUpdateRouter)
		r.Delete("/{routerID}", s.handleDeleteRouter)
	})
	r.Get("/router-runtimes", s.handleListRouterRuntimes)
	r.Post("/router-runtimes/restart", s.handleRestartRouterRuntimes)
	// LLM provider configuration
	r.Route("/providers", func(r chi.Router) {
		r.Get("/", s.handleListProviders)
		r.Put("/active", s.handleSetActiveProvider)
		r.Post("/fallback-aggregates", s.handleCreateFallbackAggregate)
		r.Get("/lmstudio/models", s.handleListLMStudioModels)
		r.Get("/omlx/models", s.handleListOMLXModels)
		r.Get("/kimi/models", s.handleListKimiModels)
		r.Get("/kimi_cli/models", s.handleListKimiCLIModels)
		r.Get("/google/models", s.handleListGoogleModels)
		r.Get("/openai/models", s.handleListOpenAIModels)
		r.Get("/openai_codex/models", s.handleListOpenAICodexModels)
		r.Get("/openrouter/models", s.handleListOpenRouterModels)
		r.Get("/openrouter/decision-models", s.handleListOpenRouterDecisionModels)
		r.Get("/opencode_zen/models", s.handleListOpenCodeZenModels)
		r.Get("/grok/models", s.handleListGrokModels)
		r.Get("/meta/models", s.handleListMetaModels)
		r.Get("/subq/models", s.handleListSubQModels)
		r.Get("/deepseek/models", s.handleListDeepSeekModels)
		r.Get("/jev/models", s.handleListJevModels)
		r.Get("/anthropic/models", s.handleListAnthropicModels)
		r.Get("/cursor/models", s.handleListCursorModels)
		r.Get("/chrome_nano/status", s.handleChromeNanoStatus)
		r.Post("/chrome_nano/download", s.handleChromeNanoDownload)
		r.Get("/{providerType}/health", s.handleProviderHealth)
		r.Post("/claude-instances", s.handleCreateClaudeInstance)
		r.Get("/usage/events", s.handleProviderUsageEvents)
		r.Post("/{providerType}/usage/enable", s.handleEnableClaudeUsage)
		r.Get("/{providerType}/usage", s.handleProviderUsage)
		r.Get("/{providerType}/usage/history", s.handleProviderUsageHistory)
		r.Get("/{providerType}/usage/tokens", s.handleProviderTokenUsage)
		r.Get("/{providerType}/usage/latency", s.handleProviderLatencyUsage)
		r.Put("/{providerType}", s.handleUpdateProvider)
		r.Delete("/{providerType}", s.handleDeleteProvider)
		r.Post("/{providerType}/test", s.handleTestProvider)
		r.Post("/test-all", s.handleTestAllProviders)

		// OpenAI Codex OAuth (import from Codex auth cache)
		r.Post("/openai_codex/oauth/import", s.handleOpenAICodexOAuthImport)
		r.Get("/openai_codex/oauth/status", s.handleOpenAICodexOAuthStatus)
		r.Delete("/openai_codex/oauth", s.handleOpenAICodexOAuthDisconnect)

		// Cursor OAuth (import from Cursor Agent CLI login session)
		r.Post("/cursor/oauth/import", s.handleCursorOAuthImport)
		r.Get("/cursor/oauth/status", s.handleCursorOAuthStatus)
		r.Delete("/cursor/oauth", s.handleCursorOAuthDisconnect)
	})
	// Agent router: {router_provider, router_model, router_reasoning_effort, agents: [{id, enabled}]};
	// GET also returns name, description and project_id per agent. Unlisted agents are enabled.
	r.Get("/agent-router", s.handleGetAgentRouter)
	r.Put("/agent-router", s.handleUpdateAgentRouter)
}

func (s *Server) registerIntegrationRoutes(r chi.Router) {
	// External channel integrations
	r.Route("/integrations", func(r chi.Router) {
		r.Get("/", s.handleListIntegrations)
		r.Post("/", s.handleCreateIntegration)
		r.Post("/test", s.handleTestIntegrationDraft)
		r.Post("/leonardo/models", s.handleListLeonardoModels)
		r.Post("/telegram/chat-ids", s.handleDiscoverTelegramChats)
		r.Post("/telegram/bot-info", s.handleTelegramBotInfo)
		r.Post("/telegram/test-message", s.handleTelegramTestMessage)
		r.Post("/telegram/check-groups", s.handleTelegramCheckGroups)
		r.Post("/telegram/test-topic", s.handleTelegramTestTopic)
		r.Post("/slack/users", s.handleSlackUsers)
		r.Post("/slack/channels", s.handleSlackChannels)
		// A2A tunnel status endpoints (no integrationID in path)
		r.Get("/a2_registry/tunnel-status", s.handleA2ATunnelStatus)
		r.Get("/a2_registry/tunnel-status/stream", s.handleA2ATunnelStatusStream)
		r.Post("/a2_registry/tunnel-reconnect", s.handleA2ATunnelReconnect)
		r.Post("/a2_registry/register-current", s.handleRegisterCurrentA2AAgent)
		r.Get("/a2_registry/local-agents", s.handleListLocalDockerAgents)
		r.Post("/a2_registry/local-agents", s.handleCreateLocalDockerAgent)
		r.Post("/a2_registry/local-agents/from-yaml", s.handleCreateLocalDockerAgentsFromYAML)
		r.Post("/a2_registry/local-agents/build-image", s.handleBuildLocalDockerAgentImage)
		r.Post("/a2_registry/local-agents/{containerID}/start", s.handleStartLocalDockerAgent)
		r.Post("/a2_registry/local-agents/{containerID}/stop", s.handleStopLocalDockerAgent)
		r.Delete("/a2_registry/local-agents/{containerID}", s.handleRemoveLocalDockerAgent)
		r.Get("/a2_registry/local-agents/{containerID}/logs", s.handleLocalDockerAgentLogs)
		r.Post("/a2_registry/local-agents/{containerID}/register", s.handleRegisterLocalDockerAgent)
		r.Get("/gmail/oauth/callback", s.handleGmailOAuthCallback)
		r.Get("/google/oauth/callback", s.handleGmailOAuthCallback)
		r.Get("/{integrationID}", s.handleGetIntegration)
		r.Put("/{integrationID}", s.handleUpdateIntegration)
		r.Delete("/{integrationID}", s.handleDeleteIntegration)
		r.Post("/{integrationID}/test", s.handleTestIntegration)
		r.Post("/{integrationID}/gmail/oauth/start", s.handleGmailOAuthStart)
		r.Get("/{integrationID}/gmail/status", s.handleGmailStatus)
		r.Post("/{integrationID}/google/oauth/start", s.handleGmailOAuthStart)
		r.Get("/{integrationID}/google/status", s.handleGmailStatus)
		r.Get("/{integrationID}/google-calendar/calendars", s.handleGoogleCalendarList)
		r.Post("/{integrationID}/telegram-user/login/start", s.handleTelegramUserLoginStart)
		r.Post("/{integrationID}/telegram-user/login/code", s.handleTelegramUserLoginCode)
		r.Post("/{integrationID}/telegram-user/login/password", s.handleTelegramUserLoginPassword)
		r.Get("/{integrationID}/telegram-user/login/status", s.handleTelegramUserLoginStatus)
		r.Get("/{integrationID}/telegram-user/dialogs", s.handleTelegramUserDialogs)
		r.Post("/{integrationID}/telegram-user/avatars", s.handleTelegramUserAvatars)
	})
}

func (s *Server) registerMCPRoutes(r chi.Router) {
	// MCP server registry and diagnostics
	r.Route("/mcp/servers", func(r chi.Router) {
		r.Get("/", s.handleListMCPServers)
		r.Post("/", s.handleCreateMCPServer)
		r.Post("/import", s.handleImportMCPServers)
		r.Get("/{serverID}", s.handleGetMCPServer)
		r.Put("/{serverID}", s.handleUpdateMCPServer)
		r.Delete("/{serverID}", s.handleDeleteMCPServer)
		r.Post("/{serverID}/test", s.handleTestMCPServer)
	})

	// Session-scoped MCP bridge for the Claude Code CLI subprocess (loopback + token guarded).
	r.Post("/mcp/sessions/{sessionID}", s.handleMCPBridge)
}

func (s *Server) registerSpeechRoutes(r chi.Router) {
	// Speech/TTS helpers (proxied through backend)
	r.Route("/speech", func(r chi.Router) {
		r.Get("/runtime", s.handleSpeechRuntime)
		r.Get("/runtime/install", s.handleSpeechRuntimeInstallJob)
		r.Get("/progress", s.handleSpeechProgress)
		r.Delete("/model-cache", s.handleDeleteSpeechModelCache)
		r.Post("/runtime/install", s.handleInstallSpeechRuntime)
		r.Get("/voices", s.handleListSpeechVoices)
		r.Get("/piper/voices", s.handleListPiperVoices)
		r.Get("/models", s.handleListSpeechModels)
		r.Post("/completion", s.handleCompletionSpeech)
		r.Post("/transcribe", s.handleTranscribeSpeech)
		r.Post("/addressee", s.handleVoiceAddressee)
		r.Get("/clips/{clipID}", s.handleGetSpeechClip)
	})
}

func (s *Server) registerMeetingRoutes(r chi.Router) {
	// Meeting capture persistence (audio + markdown notes).
	r.Route("/meetings", func(r chi.Router) {
		r.Post("/save", s.handleSaveMeetingArtifacts)
		r.Get("/list", s.handleListMeetingArtifacts)
		r.Get("/audio", s.handleGetMeetingAudio)
		r.Post("/delete", s.handleDeleteMeetingArtifacts)
		r.Post("/rename", s.handleRenameMeetingArtifacts)
		r.Post("/retranscribe", s.handleRetranscribeMeeting)
		r.Post("/summarize", s.handleSummarizeMeeting)
	})
}

func (s *Server) registerAssetRoutes(r chi.Router) {
	// Local assets exposed for session UI rendering.
	r.Route("/assets", func(r chi.Router) {
		r.Get("/images", s.handleGetImageAsset)
		r.Get("/generated", s.handleGetGeneratedAsset)
	})
}

func (s *Server) registerDeviceRoutes(r chi.Router) {
	// Local device helpers.
	r.Route("/devices", func(r chi.Router) {
		r.Get("/cameras", s.handleListCameraDevices)
		r.Post("/access", s.handleDeviceAccess)
		r.Post("/ssh/browse", s.handleDeviceSSHBrowse)
	})
}

func (s *Server) registerBrowserChromeRoutes(r chi.Router) {
	// Browser Chrome tool management
	r.Route("/browser-chrome", func(r chi.Router) {
		r.Get("/preview/status", s.handleBrowserChromePreviewStatus)
		r.Get("/preview/frames", s.handleBrowserChromePreviewFrames)
		r.Get("/profile-status", s.handleBrowserChromeProfileStatus)
		r.Post("/create-profile", s.handleBrowserChromeCreateProfile)
		r.Post("/launch", s.handleBrowserChromeLaunch)
	})
}

func (s *Server) registerBrowserActRoutes(r chi.Router) {
	r.Get("/browser-act/settings", s.handleGetBrowserActSettings)
	r.Put("/browser-act/settings", s.handleUpdateBrowserActSettings)
	r.Post("/system-one/test", s.handleTestSystemOne)
}

func (s *Server) registerSessionRoutes(r chi.Router) {
	// Session endpoints
	r.Route("/sessions", func(r chi.Router) {
		r.Get("/", s.handleListSessions)
		r.Post("/", s.handleCreateSession)
		r.Post("/import", s.handleImportSession)
		r.Post("/queue/pause", s.handlePauseQueuedSessions)
		r.Post("/queue/resume", s.handleResumeQueuedSessions)
		r.Post("/queue/start", s.handleStartQueuedSessions)
		r.Post("/queue/dismiss", s.handleDismissQueuedSessions)
		r.Post("/queue/continue", s.handleContinueSessions)
		r.Post("/queue/requeue", s.handleRequeueSessions)
		// Static /events must be registered before /{sessionID} so "events" is not a session id.
		r.Get("/events", s.handleSessionCatalogEvents)
		r.Get("/{sessionID}/log", s.handleDownloadSessionLog)
		r.Get("/{sessionID}/events", s.handleSessionEvents)
		r.Get("/{sessionID}", s.handleGetSession)
		r.Delete("/{sessionID}", s.handleDeleteSession)
		r.Post("/{sessionID}/cancel", s.handleCancelSession)
		r.Post("/{sessionID}/compact", s.handleCompactSessionContext)
		r.Put("/{sessionID}/project", s.handleUpdateSessionProject)
		r.Put("/{sessionID}/title", s.handleUpdateSessionTitle)
		r.Put("/{sessionID}/provider", s.handleUpdateSessionProviderTransition)
		r.Put("/{sessionID}/reasoning-effort", s.handleUpdateSessionReasoningEffort)
		r.Get("/{sessionID}/provider-transitions", s.handleListProviderTransitions)
		r.Post("/{sessionID}/provider-transitions", s.handleCreateProviderTransition)
		r.Post("/{sessionID}/provider-transitions/{transitionID}/decision", s.handleProviderTransitionDecision)
		r.Post("/{sessionID}/provider-transitions/{transitionID}/resume", s.handleResumeProviderTransition)
		r.Put("/{sessionID}/needs-feedback", s.handleUpdateSessionNeedsFeedback)
		r.Post("/{sessionID}/archive", s.handleArchiveSession)
		r.Get("/{sessionID}/archive-progress", s.handleArchiveProgress)
		r.Get("/{sessionID}/complete-preview", s.handleCompletePreview)
		r.Post("/{sessionID}/convert-to-task", s.handleConvertSessionToTask)
		r.Post("/{sessionID}/unarchive", s.handleUnarchiveSession)
		r.Post("/{sessionID}/worktree/handoff", s.handleSessionWorktreeHandoff)
		r.Post("/{sessionID}/chat", s.handleChat)
		r.Post("/{sessionID}/chat/stream", s.handleChatStream)
		r.Post("/{sessionID}/inject", s.handleInjectSessionMessage)
		r.Get("/{sessionID}/queue", s.handleListPendingMessages)
		r.Post("/{sessionID}/queue", s.handleQueuePendingMessage)
		r.Patch("/{sessionID}/queue/{messageID}", s.handleUpdatePendingMessage)
		r.Delete("/{sessionID}/queue/{messageID}", s.handleDeletePendingMessage)
		r.Post("/{sessionID}/run-mode", s.handleOverrideSessionRunMode)
		r.Post("/{sessionID}/queue/{messageID}/steer", s.handleSteerPendingMessage)
		r.Get("/{sessionID}/question", s.handleGetPendingQuestion)
		r.Post("/{sessionID}/answer", s.handleAnswerQuestion)
		r.Get("/{sessionID}/approval", s.handleGetSessionApproval)
		r.Post("/{sessionID}/approval/{requestID}", s.handleSubmitSessionApproval)
		r.Post("/{sessionID}/start", s.handleStartSession)
		r.Post("/{sessionID}/suggestions/dismiss", s.handleDismissSessionSuggestions)
		r.Post("/{sessionID}/prompt-edit", s.handleSessionPromptEdit)
		r.Get("/{sessionID}/task-progress", s.handleGetTaskProgress)
	})
}

func (s *Server) registerSessionTemplateRoutes(r chi.Router) {
	// Reusable templates for pre-filling new session prompts.
	r.Route("/session-templates", func(r chi.Router) {
		r.Get("/", s.handleListSessionTemplates)
		r.Post("/", s.handleCreateSessionTemplate)
		r.Get("/{templateID}", s.handleGetSessionTemplate)
		r.Put("/{templateID}", s.handleUpdateSessionTemplate)
		r.Delete("/{templateID}", s.handleDeleteSessionTemplate)
	})
}

func (s *Server) registerProjectRoutes(r chi.Router) {
	// Projects endpoints (optional grouping for sessions)
	r.Route("/projects", func(r chi.Router) {
		r.Get("/", s.handleListProjects)
		r.Post("/", s.handleCreateProject)
		// Static routes must come before dynamic {projectID} route.
		r.Get("/tree", s.handleListProjectTree)
		r.Get("/git/status", s.handleProjectGitStatus)
		r.Post("/git/init", s.handleProjectGitInit)
		r.Get("/git/diff", s.handleProjectGitFileDiff)
		r.Get("/git/head-raw", s.handleProjectGitHeadFileRaw)
		r.Get("/git/branch-changes", s.handleProjectGitBranchChanges)
		r.Get("/git/branch-diff", s.handleProjectGitBranchDiff)
		r.Get("/git/history", s.handleProjectGitHistory)
		r.Get("/git/branches", s.handleListProjectGitLocalBranches)
		r.Post("/git/branches/delete", s.handleDeleteProjectGitLocalBranches)
		r.Get("/git/events", s.handleProjectGitEvents)
		r.Get("/git/progress", s.handleProjectGitProgress)
		r.Get("/fs/events", s.handleProjectFsEvents)
		r.Get("/git/commit-files", s.handleProjectGitCommitFiles)
		r.Get("/git/commit-diff", s.handleProjectGitCommitDiff)
		r.Get("/git/pr-description", s.handleGetProjectGitPRDescription)
		r.Put("/git/pr-description", s.handleSaveProjectGitPRDescription)
		r.Get("/git/code-review", s.handleGetProjectCodeReview)
		r.Get("/tests", s.handleProjectTestsDiscovery)
		r.Get("/tests/branch-cache", s.handleProjectTestsBranchCache)
		r.Post("/tests/branch-cache/refresh", s.handleProjectTestsBranchCacheRefresh)
		r.Post("/tests/branch-cache/refresh/stream", s.handleProjectTestsBranchCacheRefreshStream)
		r.Post("/tests/run", s.handleProjectTestsRun)
		r.Post("/tests/run/stream", s.handleProjectTestsRunStream)
		r.Post("/tests/coverage", s.handleProjectTestsCoverage)
		r.Get("/security", s.handleProjectSecurityGet)
		r.Post("/security/scan", s.handleProjectSecurityScan)
		r.Post("/git/stage", s.handleProjectGitStageFile)
		r.Post("/git/stage-all", s.handleProjectGitStageAllFiles)
		r.Post("/git/unstage", s.handleProjectGitUnstageFile)
		r.Post("/git/discard", s.handleProjectGitDiscardFile)
		r.Post("/git/commit-message", s.handleProjectGitCommitMessageSuggestion)
		r.Post("/git/pr-description/generate", s.handleGenerateProjectGitPRDescription)
		r.Post("/git/code-review/replies", s.handleReplyProjectCodeReview)
		r.Post("/git/push", s.handleProjectGitPush)
		r.Post("/git/pull", s.handleProjectGitPull)
		r.Post("/git/checkout", s.handleProjectGitCheckout)
		r.Post("/git/merge", s.handleProjectGitMerge)
		r.Post("/git/commit", s.handleProjectGitCommit)
		r.Get("/file", s.handleGetProjectFile)
		r.Get("/file/raw", s.handleGetProjectFileRaw)
		r.Get("/search", s.handleProjectSearch)
		r.Get("/recent-files", s.handleListProjectRecentFiles)
		r.Post("/file", s.handleUpsertProjectFile)
		r.Put("/file", s.handleUpsertProjectFile)
		r.Delete("/file", s.handleDeleteProjectFile)
		r.Post("/file/move", s.handleMoveProjectFile)
		r.Post("/file/upload", s.handleUploadProjectFiles)
		r.Post("/folder", s.handleCreateProjectFolder)
		r.Post("/rename", s.handleRenameProjectEntry)
		// Dynamic route must come last.
		r.Post("/{projectID}/agents/shared", s.handleAttachSharedAgent)
		r.Get("/{projectID}/agents/availability", s.handleListProjectAgentAvailability)
		r.Get("/{projectID}", s.handleGetProject)
		r.Put("/{projectID}", s.handleUpdateProject)
		r.Delete("/{projectID}", s.handleDeleteProject)
		r.Get("/{projectID}/remote-sessions", s.handleListProjectRemoteSessions)
		r.Post("/{projectID}/remote-sessions", s.handleCreateProjectRemoteSession)
		r.Post("/{projectID}/sessions/transfer", s.handleTransferProjectSessions)
		r.Get("/{projectID}/loops/tick", s.handleGetProjectLoopTick)
		r.Put("/{projectID}/loops/tick", s.handleUpdateProjectLoopTick)
		r.Get("/{projectID}/worktrees", s.handleListProjectWorktrees)
		r.Post("/{projectID}/worktrees", s.handleCreateProjectWorktree)
		r.Delete("/{projectID}/worktrees", s.handleDeleteProjectWorktree)

		// Path-style so relative assets in an HTML preview resolve next to the file.
		r.Get("/{projectID}/preview/*", s.handleGetProjectFilePreview)
		r.Get("/{projectID}/databases", s.handleListProjectDatabases)
		r.Post("/{projectID}/databases", s.handleCreateProjectDatabase)
		r.Post("/{projectID}/databases/diagnose", s.handleDiagnoseProjectDatabase)
		r.Put("/{projectID}/databases/{dbID}", s.handleUpdateProjectDatabase)
		r.Delete("/{projectID}/databases/{dbID}", s.handleDeleteProjectDatabase)
		r.Get("/{projectID}/databases/{dbID}/schemas", s.handleProjectDatabaseListSchemas)
		r.Get("/{projectID}/databases/{dbID}/tables", s.handleProjectDatabaseListTables)
		r.Get("/{projectID}/databases/{dbID}/tables/{tableName}/schema", s.handleProjectDatabaseTableSchema)
		r.Patch("/{projectID}/databases/{dbID}/tables/{tableName}/cells", s.handleProjectDatabaseUpdateCell)
		r.Get("/{projectID}/databases/{dbID}/tables/{tableName}/columns/{columnName}/analytics", s.handleProjectDatabaseColumnAnalytics)
		r.Post("/{projectID}/databases/{dbID}/query", s.handleProjectDatabaseQuery)

		r.Get("/{projectID}/people", s.handleListProjectPeople)
		r.Post("/{projectID}/people", s.handleCreateProjectPerson)
		r.Put("/{projectID}/people", s.handleSaveProjectPerson)
		r.Put("/{projectID}/people/telegram-link", s.handleLinkProjectPersonTelegram)
		r.Put("/{projectID}/people/linkedin-sync", s.handleSyncProjectPersonLinkedIn)

		r.Get("/{projectID}/tasks", s.handleListProjectTasks)
		r.Post("/{projectID}/tasks", s.handleCreateProjectTask)
		r.Get("/{projectID}/tasks/import", s.handleProjectTaskImportStatus)
		r.Post("/{projectID}/tasks/import/next", s.handleImportNextProjectTask)
		r.Get("/{projectID}/tasks/{taskRef}", s.handleGetProjectTask)
		r.Patch("/{projectID}/tasks/{taskRef}", s.handleUpdateProjectTask)
		r.Delete("/{projectID}/tasks/{taskRef}", s.handleDeleteProjectTask)
	})
}

func (s *Server) registerJobRoutes(r chi.Router) {
	// Recurring jobs endpoints
	r.Route("/jobs", func(r chi.Router) {
		r.Get("/", s.handleListJobs)
		r.Post("/", s.handleCreateJob)
		r.Put("/order", s.handleSaveJobOrder)
		r.Get("/{jobID}", s.handleGetJob)
		r.Put("/{jobID}", s.handleUpdateJob)
		r.Delete("/{jobID}", s.handleDeleteJob)
		r.Post("/{jobID}/run", s.handleRunJobNow)
		r.Post("/{jobID}/inline-instructions", s.handleInlineJobInstructions)
		r.Get("/{jobID}/executions", s.handleListJobExecutions)
		r.Get("/{jobID}/sessions", s.handleListJobSessions)
		// Event-triggered loops (hooks)
		r.Post("/{jobID}/trigger", s.handleTriggerJob)
		r.Post("/{jobID}/webhook", s.handleConnectJobWebhook)
		r.Delete("/{jobID}/webhook", s.handleDisconnectJobWebhook)
		r.Get("/{jobID}/webhook/repository", s.handleGetJobWebhookRepository)
		r.Post("/{jobID}/webhook/bitbucket", s.handleRegisterJobBitbucketWebhook)
		r.Post("/{jobID}/webhook/circleci", s.handleRegisterJobCircleCIWebhook)
	})
}

func (s *Server) registerMindRoutes(r chi.Router) {
	// My Mind filesystem endpoints
	r.Route("/mind", func(r chi.Router) {
		r.Get("/config", s.handleGetMindConfig)
		r.Put("/config", s.handleUpdateMindConfig)
		r.Get("/browse", s.handleBrowseMindDirectories)
		r.Get("/tree", s.handleListMindTree)
		r.Get("/file", s.handleGetMindFile)
		r.Get("/file/raw", s.handleGetMindFileRaw)
		r.Post("/file", s.handleUpsertMindFile)
		r.Put("/file", s.handleUpsertMindFile)
		r.Delete("/file", s.handleDeleteMindFile)
		r.Post("/file/move", s.handleMoveMindFile)
		r.Post("/folder", s.handleCreateMindFolder)
		r.Post("/rename", s.handleRenameMindEntry)
	})
}

func (s *Server) registerSubAgentRoutes(r chi.Router) {
	// Sub-agents
	r.Route("/sub-agents", func(r chi.Router) {
		r.Get("/", s.handleListSubAgents)
		r.Post("/", s.handleCreateSubAgent)
		r.Post("/instruction-estimate", s.handleEstimateSubAgentInstructionsDraft)
		r.Get("/{subAgentID}", s.handleGetSubAgent)
		r.Put("/{subAgentID}", s.handleUpdateSubAgent)
		r.Delete("/{subAgentID}", s.handleDeleteSubAgent)
		r.Post("/{subAgentID}/instruction-estimate", s.handleEstimateSubAgentInstructions)
		r.Get("/{subAgentID}/yaml", s.handleExportSubAgentYAML)
	})

	// Unified agent model across host sub-agents and local Docker agents.
	r.Route("/unified-agents", func(r chi.Router) {
		r.Get("/", s.handleListUnifiedAgents)
		r.Post("/import-yaml", s.handleImportAgentYAML)
		r.Post("/{agentDefID}/start", s.handleStartUnifiedAgent)
		r.Get("/{agentDefID}/yaml", s.handleExportAgentDefinitionYAML)
		r.Get("/{agentDefID}/avatar", s.handleGetAgentAvatar)
		r.Put("/{agentDefID}/avatar", s.handleUploadAgentAvatar)
		r.Delete("/{agentDefID}/avatar", s.handleDeleteAgentAvatar)
		r.Delete("/{agentDefID}", s.handleDeleteAgentDefinition)
	})
}

func (s *Server) registerToolRoutes(r chi.Router) {
	// Tool definitions (for UI tool selection in sub-agent config)
	r.Get("/tools/definitions", s.handleListToolDefinitions)
}

func (s *Server) registerSkillRoutes(r chi.Router) {
	// Skills helpers (folder selection and markdown discovery)
	r.Route("/skills", func(r chi.Router) {
		r.Get("/builtin", s.handleListBuiltInSkills)
		r.Get("/integration-backed", s.handleListIntegrationBackedSkills)
		r.Get("/browse", s.handleBrowseSkillDirectories)
		r.Get("/discover", s.handleDiscoverSkills)
		r.Get("/available", s.handleListAvailableSkills)
		r.Get("/registry/search", s.handleSearchRegistry)
		r.Post("/registry/install", s.handleInstallSkill)
		r.Post("/move", s.handleMoveSkill)
		r.Delete("/delete", s.handleDeleteSkill)
	})
}
