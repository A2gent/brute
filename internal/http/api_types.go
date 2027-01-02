// api_types.go keeps HTTP request/response DTOs separate from handler logic while preserving behavior.
package http

import (
	"encoding/json"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"time"
)

// CreateSessionRequest represents a request to create a new session
type CreateSessionRequest struct {
	AgentID         string                `json:"agent_id"`
	Task            string                `json:"task,omitempty"`
	Images          []MessageImagePayload `json:"images,omitempty"`
	ParentID        string                `json:"parent_id,omitempty"`
	LinkType        string                `json:"link_type,omitempty"`
	Provider        string                `json:"provider,omitempty"`
	Model           string                `json:"model,omitempty"`
	ReasoningEffort string                `json:"reasoning_effort,omitempty"`
	TaskEffort      string                `json:"task_effort,omitempty"`
	ProjectID       string                `json:"project_id,omitempty"`
	TaskID          string                `json:"task_id,omitempty"`
	SubAgentID      string                `json:"sub_agent_id,omitempty"` // Optional sub-agent to use for this session
	// Optional direct agent targets. Unified agents are saved sub-agents or YAML-backed agent definitions;
	// Docker agents reference an already running local Brute container.
	UnifiedAgentID string `json:"unified_agent_id,omitempty"`
	DockerAgentID  string `json:"docker_agent_id,omitempty"`
	AgentAutoRoute bool   `json:"agent_auto_route,omitempty"`
	// Optional branch for the session worktree (worktree-enabled projects); defaults to a2gent/<session-short-id>.
	// An existing branch is continued instead of created.
	Branch string `json:"branch,omitempty"`
	// Optional ref a new worktree branch starts from; defaults to the project worktrees base ref.
	BaseRef string `json:"base_ref,omitempty"`
	// Worktree picks where a project session works when worktrees are enabled: "main" for the
	// main project folder, "new" for a worktree the agent creates itself before changing code,
	// a session ID to share that session's worktree, empty for a new worktree created up front.
	Worktree  string `json:"worktree,omitempty"`
	Queued    bool   `json:"queued,omitempty"`     // If true, create session without starting it
	QueueMode string `json:"queue_mode,omitempty"` // "serial" queues, "now" starts immediately, "auto" classifies task effects.
	// With queue_mode "serial", the queued session waits until resumed instead of starting as soon as a worker is free.
	QueuePaused bool                   `json:"queue_paused,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
}

// CreateSessionResponse represents a response after creating a session
type CreateSessionResponse struct {
	ID              string                   `json:"id"`
	AgentID         string                   `json:"agent_id"`
	ParentID        string                   `json:"parent_id,omitempty"`
	LinkType        string                   `json:"link_type,omitempty"`
	ProjectID       string                   `json:"project_id,omitempty"`
	Provider        string                   `json:"provider,omitempty"`
	Model           string                   `json:"model,omitempty"`
	ReasoningEffort string                   `json:"reasoning_effort,omitempty"`
	TaskEffort      string                   `json:"task_effort,omitempty"`
	Status          string                   `json:"status"`
	CreatedAt       time.Time                `json:"created_at"`
	RunModeDecision *session.RunModeDecision `json:"run_mode_decision,omitempty"`
}

type PromptCachePayload struct {
	Provider          string    `json:"provider"`
	Model             string    `json:"model,omitempty"`
	LastRequestAt     time.Time `json:"last_request_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	TTLSeconds        int       `json:"ttl_seconds"`
	CachedInputTokens int       `json:"cached_input_tokens"`
	HitObserved       bool      `json:"hit_observed"`
	Estimated         bool      `json:"estimated"`
}

// SessionResponse represents a session with its messages
type SessionResponse struct {
	ID             string `json:"id"`
	AgentID        string `json:"agent_id"`
	ParentID       string `json:"parent_id,omitempty"`
	LinkType       string `json:"link_type,omitempty"`
	JobID          string `json:"job_id,omitempty"`
	JobTriggerType string `json:"job_trigger_type,omitempty"`
	// Channel is the outside channel the session is linked to (for example "telegram"); ChannelDetail narrows it
	// (the Telegram topic name).
	Channel                string                       `json:"channel,omitempty"`
	ChannelDetail          string                       `json:"channel_detail,omitempty"`
	ProjectID              string                       `json:"project_id,omitempty"`
	Provider               string                       `json:"provider,omitempty"`
	Model                  string                       `json:"model,omitempty"`
	ReasoningEffort        string                       `json:"reasoning_effort,omitempty"`
	TaskEffort             string                       `json:"task_effort,omitempty"`
	RoutedProvider         string                       `json:"routed_provider,omitempty"`
	RoutedModel            string                       `json:"routed_model,omitempty"`
	RoutedRule             string                       `json:"routed_rule,omitempty"`
	RoutedReason           string                       `json:"routed_reason,omitempty"`
	FallbackActiveProvider string                       `json:"fallback_active_provider,omitempty"`
	FallbackActiveModel    string                       `json:"fallback_active_model,omitempty"`
	Title                  string                       `json:"title"`
	Summary                string                       `json:"summary,omitempty"`
	Status                 string                       `json:"status"`
	ActiveRuns             int                          `json:"active_runs"`
	TotalTokens            int                          `json:"total_tokens"`
	InputTokens            int                          `json:"input_tokens"`
	OutputTokens           int                          `json:"output_tokens"`
	CachedInputTokens      int                          `json:"cached_input_tokens,omitempty"`
	ReasoningTokens        int                          `json:"reasoning_tokens,omitempty"`
	CurrentContextTokens   int                          `json:"current_context_tokens"`
	ModelContextWindow     int                          `json:"model_context_window"`
	RunDurationSeconds     int64                        `json:"run_duration_seconds"`
	TaskProgress           string                       `json:"task_progress,omitempty"`
	ToolCallCount          int                          `json:"tool_call_count,omitempty"`
	ProviderFailures       []ProviderFailurePayload     `json:"provider_failures,omitempty"`
	PromptCache            *PromptCachePayload          `json:"prompt_cache,omitempty"`
	LLMLatency             *LLMLatencyPayload           `json:"llm_latency,omitempty"`
	CreatedAt              time.Time                    `json:"created_at"`
	UpdatedAt              time.Time                    `json:"updated_at"`
	ArchivedAt             *time.Time                   `json:"archived_at,omitempty"`
	Messages               []MessageResponse            `json:"messages"`
	InitialUserMessage     *MessageResponse             `json:"initial_user_message"`
	MessagePage            *MessagePagePayload          `json:"message_page,omitempty"`
	SystemPromptSnapshot   *SystemPromptSnapshotPayload `json:"system_prompt_snapshot,omitempty"`
	Metadata               map[string]interface{}       `json:"metadata,omitempty"`
	// A2A outbound fields — set for sessions used to contact remote agents.
	A2AOutbound        bool                     `json:"a2a_outbound,omitempty"`
	A2ATargetAgentID   string                   `json:"a2a_target_agent_id,omitempty"`
	A2ATargetAgentName string                   `json:"a2a_target_agent_name,omitempty"`
	RunModeDecision    *session.RunModeDecision `json:"run_mode_decision,omitempty"`
	Worktree           *SessionWorktreePayload  `json:"worktree,omitempty"`
	// MainFolder: the project uses worktrees, but this session works in the main project folder.
	MainFolder bool                   `json:"main_folder,omitempty"`
	Waiting    *SessionWaitingPayload `json:"waiting,omitempty"`
}

type SessionWaitingPayload struct {
	Tool  string `json:"tool"`
	Since string `json:"since"`
}

type ProviderFailurePayload struct {
	Timestamp     time.Time `json:"timestamp"`
	Provider      string    `json:"provider,omitempty"`
	Model         string    `json:"model,omitempty"`
	Attempt       int       `json:"attempt,omitempty"`
	MaxAttempts   int       `json:"max_attempts,omitempty"`
	NodeIndex     int       `json:"node_index,omitempty"`
	TotalNodes    int       `json:"total_nodes,omitempty"`
	Phase         string    `json:"phase,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	FallbackTo    string    `json:"fallback_to,omitempty"`
	FallbackModel string    `json:"fallback_model,omitempty"`
}

type SystemPromptSnapshotPayload struct {
	BasePrompt        string                             `json:"base_prompt"`
	CombinedPrompt    string                             `json:"combined_prompt"`
	BaseEstimated     int                                `json:"base_estimated_tokens"`
	CombinedEstimated int                                `json:"combined_estimated_tokens"`
	ToolsEstimated    int                                `json:"tools_estimated_tokens,omitempty"`
	Blocks            []SystemPromptBlockSnapshotPayload `json:"blocks"`
}

type SystemPromptBlockSnapshotPayload struct {
	Type            string `json:"type"`
	Value           string `json:"value"`
	Enabled         bool   `json:"enabled"`
	ResolvedContent string `json:"resolved_content,omitempty"`
	SourcePath      string `json:"source_path,omitempty"`
	Error           string `json:"error,omitempty"`
	EstimatedTokens int    `json:"estimated_tokens"`
}

// MessageResponse represents a message in a session
type MessageResponse struct {
	Provenance   *llm.Provenance        `json:"provenance,omitempty"`
	ID           string                 `json:"id,omitempty"`
	Role         string                 `json:"role"`
	Content      string                 `json:"content"`
	Images       []MessageImagePayload  `json:"images,omitempty"`
	ToolCalls    []ToolCallResponse     `json:"tool_calls,omitempty"`
	ToolResults  []ToolResultResponse   `json:"tool_results,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
	Timestamp    time.Time              `json:"timestamp"`
	InputTokens  int                    `json:"input_tokens,omitempty"`
	OutputTokens int                    `json:"output_tokens,omitempty"`
}

type MessageImagePayload struct {
	Path       string `json:"path,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Name       string `json:"name,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	URL        string `json:"url,omitempty"`
}

// ToolCallResponse represents a tool call
type ToolCallResponse struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Input            json.RawMessage `json:"input"`
	ThoughtSignature string          `json:"thought_signature,omitempty"`
	InputTokens      int             `json:"input_tokens,omitempty"`
	OutputTokens     int             `json:"output_tokens,omitempty"`
}

// ToolResultResponse represents a tool result
type ToolResultResponse struct {
	ToolCallID string                 `json:"tool_call_id"`
	Content    string                 `json:"content"`
	IsError    bool                   `json:"is_error"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	Name       string                 `json:"name,omitempty"` // Tool name (required by Gemini)
	DurationMs int64                  `json:"duration_ms"`
}

// ChatRequest represents a chat message request
type ChatRequest struct {
	Message string                `json:"message"`
	Images  []MessageImagePayload `json:"images,omitempty"`
}

// ChatResponse represents a chat response
type ChatResponse struct {
	Content  string            `json:"content"`
	Messages []MessageResponse `json:"messages"`
	Status   string            `json:"status"`
	Usage    UsageResponse     `json:"usage"`
}

type ChatStreamEvent struct {
	ProviderTransitions    []session.ProviderTransition `json:"provider_transitions,omitempty"`
	Transition             *session.ProviderTransition  `json:"transition,omitempty"`
	Provenance             *llm.Provenance              `json:"provenance,omitempty"`
	Type                   string                       `json:"type"`
	Delta                  string                       `json:"delta,omitempty"`
	Content                string                       `json:"content,omitempty"`
	Message                *MessageResponse             `json:"message,omitempty"`
	Messages               []MessageResponse            `json:"messages,omitempty"`
	Status                 string                       `json:"status,omitempty"`
	Usage                  *UsageResponse               `json:"usage,omitempty"`
	Error                  string                       `json:"error,omitempty"`
	Question               *session.QuestionData        `json:"question,omitempty"`
	ToolCalls              []StreamToolCallEvent        `json:"tool_calls,omitempty"`
	ToolProgress           *StreamToolProgressEvent     `json:"tool_progress,omitempty"`
	ToolResult             *StreamToolResultEvent       `json:"tool_result,omitempty"`
	Provider               *StreamProviderEvent         `json:"provider,omitempty"`
	RoutedProvider         string                       `json:"routed_provider,omitempty"`
	RoutedModel            string                       `json:"routed_model,omitempty"`
	RoutedRule             string                       `json:"routed_rule,omitempty"`
	RoutedReason           string                       `json:"routed_reason,omitempty"`
	FallbackActiveProvider string                       `json:"fallback_active_provider,omitempty"`
	FallbackActiveModel    string                       `json:"fallback_active_model,omitempty"`
	PromptCache            *PromptCachePayload          `json:"prompt_cache,omitempty"`
	Step                   int                          `json:"step,omitempty"`
	TurnID                 string                       `json:"turn_id,omitempty"`
	RuntimeTool            *StreamRuntimeToolEvent      `json:"runtime_tool,omitempty"`
	Cost                   *StreamRuntimeCostEvent      `json:"cost,omitempty"`
	RuntimeWarning         *StreamRuntimeWarningPayload `json:"runtime_warning,omitempty"`
	Approval               *NativeToolApprovalResponse  `json:"approval,omitempty"`
	// PendingMessages is set on queue_updated events and always carries the full list
	// (an empty list is meaningful), so it is not omitempty.
	PendingMessages []PendingMessageResponse `json:"pending_messages,omitempty"`
}

// PendingMessageResponse is a user message queued behind the active run.
type PendingMessageResponse struct {
	ID        string                `json:"id"`
	Content   string                `json:"content"`
	Images    []MessageImagePayload `json:"images,omitempty"`
	CreatedAt string                `json:"created_at"`
}

// NativeToolApprovalResponse matches Caesar's pending approval DTO.
type NativeToolApprovalResponse struct {
	RequestID string                       `json:"request_id"`
	SessionID string                       `json:"session_id"`
	ToolUseID string                       `json:"tool_use_id,omitempty"`
	ToolName  string                       `json:"tool_name"`
	Input     map[string]interface{}       `json:"input"`
	Reason    string                       `json:"reason,omitempty"`
	Kind      string                       `json:"kind"`
	Questions []NativeToolApprovalQuestion `json:"questions,omitempty"`
	CreatedAt string                       `json:"created_at"`
	ExpiresAt string                       `json:"expires_at,omitempty"`
	Status    string                       `json:"status,omitempty"`
}

type NativeToolApprovalQuestion struct {
	Question string                             `json:"question"`
	Header   string                             `json:"header"`
	Options  []NativeToolApprovalQuestionOption `json:"options"`
	Multiple bool                               `json:"multiple"`
	Custom   bool                               `json:"custom"`
}

type NativeToolApprovalQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	ImageURL    string `json:"image_url,omitempty"`
	AudioURL    string `json:"audio_url,omitempty"`
}

// StreamToolCallEvent represents a tool call in a stream event.
type StreamToolCallEvent struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Input            json.RawMessage `json:"input"`
	ThoughtSignature string          `json:"thought_signature,omitempty"`
}

type StreamToolProgressEvent struct {
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	ToolName   string                 `json:"tool_name,omitempty"`
	Status     string                 `json:"status,omitempty"`
	Content    string                 `json:"content,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
}

// StreamToolResultEvent represents a tool result in a stream event.
type StreamToolResultEvent struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	IsError    bool   `json:"is_error"`
	DurationMs *int64 `json:"duration_ms,omitempty"`
}

type StreamProviderEvent struct {
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
	Attempt       int    `json:"attempt,omitempty"`
	MaxAttempts   int    `json:"max_attempts,omitempty"`
	NodeIndex     int    `json:"node_index,omitempty"`
	TotalNodes    int    `json:"total_nodes,omitempty"`
	Phase         string `json:"phase,omitempty"`
	Reason        string `json:"reason,omitempty"`
	FallbackTo    string `json:"fallback_to,omitempty"`
	FallbackModel string `json:"fallback_model,omitempty"`
	Recovered     bool   `json:"recovered,omitempty"`
}

// StreamRuntimeToolEvent describes Claude/native runtime tool lifecycle progress.
type StreamRuntimeToolEvent struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Index     int    `json:"index"`
	InputJSON string `json:"input_json"`
	StartedAt string `json:"started_at,omitempty"`
}

// StreamRuntimeCostEvent describes provider runtime cost metadata.
type StreamRuntimeCostEvent struct {
	TotalCostUSD  float64 `json:"total_cost_usd"`
	DurationMS    int64   `json:"duration_ms"`
	DurationAPIMS int64   `json:"duration_api_ms"`
	NumTurns      int     `json:"num_turns"`
}

// StreamRuntimeWarningPayload describes non-fatal runtime status updates.
type StreamRuntimeWarningPayload struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

// UsageResponse represents token usage
type UsageResponse struct {
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	CachedInputTokens int `json:"cached_input_tokens,omitempty"`
	ReasoningTokens   int `json:"reasoning_tokens,omitempty"`
}

func usageResponseFromLLM(usage llm.TokenUsage) UsageResponse {
	return UsageResponse{
		InputTokens:       usage.InputTokens,
		OutputTokens:      usage.OutputTokens,
		CachedInputTokens: usage.CachedInputTokens,
		ReasoningTokens:   usage.ReasoningTokens,
	}
}

// SessionListItem represents a session in the list
type SessionListItem struct {
	ID                 string                 `json:"id"`
	AgentID            string                 `json:"agent_id"`
	ParentID           string                 `json:"parent_id,omitempty"`
	LinkType           string                 `json:"link_type,omitempty"`
	JobID              string                 `json:"job_id,omitempty"`
	JobTriggerType     string                 `json:"job_trigger_type,omitempty"`
	Channel            string                 `json:"channel,omitempty"`
	ChannelDetail      string                 `json:"channel_detail,omitempty"`
	ProjectID          string                 `json:"project_id,omitempty"`
	Provider           string                 `json:"provider,omitempty"`
	Model              string                 `json:"model,omitempty"`
	RoutedProvider     string                 `json:"routed_provider,omitempty"`
	RoutedModel        string                 `json:"routed_model,omitempty"`
	Title              string                 `json:"title"`
	Summary            string                 `json:"summary,omitempty"`
	Status             string                 `json:"status"`
	TotalTokens        int                    `json:"total_tokens"`
	InputTokens        int                    `json:"input_tokens"`
	OutputTokens       int                    `json:"output_tokens"`
	CachedInputTokens  int                    `json:"cached_input_tokens,omitempty"`
	BilledInputTokens  int                    `json:"billed_input_tokens,omitempty"`
	RunDurationSeconds int64                  `json:"run_duration_seconds"`
	TaskProgress       string                 `json:"task_progress,omitempty"`
	ToolCallCount      int                    `json:"tool_call_count,omitempty"`
	PromptCache        *PromptCachePayload    `json:"prompt_cache,omitempty"`
	CreatedAt          time.Time              `json:"created_at"`
	UpdatedAt          time.Time              `json:"updated_at"`
	ArchivedAt         *time.Time             `json:"archived_at,omitempty"`
	Metadata           map[string]interface{} `json:"metadata,omitempty"`
	// A2A inbound fields — only set for sessions created from A2A tunnel requests.
	A2AInbound         bool   `json:"a2a_inbound,omitempty"`
	A2ASourceAgentID   string `json:"a2a_source_agent_id,omitempty"`
	A2ASourceAgentName string `json:"a2a_source_agent_name,omitempty"`
	// Deleted marks an updated_since tombstone; only ID/ProjectID are set.
	Deleted         bool                     `json:"deleted,omitempty"`
	RunModeDecision *session.RunModeDecision `json:"run_mode_decision,omitempty"`
	Worktree        *SessionWorktreePayload  `json:"worktree,omitempty"`
	MainFolder      bool                     `json:"main_folder,omitempty"`
	Waiting         *SessionWaitingPayload   `json:"waiting,omitempty"`
}

// SubAgentRequest represents a request to create or update a sub-agent.
type SubAgentRequest struct {
	Name              string   `json:"name"`
	ProjectID         string   `json:"project_id,omitempty"`
	Provider          string   `json:"provider"`
	Model             string   `json:"model,omitempty"`
	EnabledTools      []string `json:"enabled_tools,omitempty"`
	InstructionBlocks string   `json:"instruction_blocks,omitempty"`
	// ProjectIntegrationsOnly limits the agent to its project's integrations.
	ProjectIntegrationsOnly bool `json:"project_integrations_only"`
}

// SubAgentResponse represents a sub-agent in API responses.
type SubAgentResponse struct {
	ID                      string   `json:"id"`
	Name                    string   `json:"name"`
	ProjectID               string   `json:"project_id,omitempty"`
	Provider                string   `json:"provider"`
	Model                   string   `json:"model"`
	EnabledTools            []string `json:"enabled_tools"`
	InstructionBlocks       string   `json:"instruction_blocks"`
	ProjectIntegrationsOnly bool     `json:"project_integrations_only"`
	CreatedAt               string   `json:"created_at"`
	UpdatedAt               string   `json:"updated_at"`
}

// ToolDefinitionResponse is a minimal tool info for UI.
type ToolDefinitionResponse struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Group is the optional tool group ("" = core, always sent).
	Group string `json:"group,omitempty"`
	// EstimatedTokens approximates what the full definition (name, description,
	// schema) costs per request, so tool-list size can be measured.
	EstimatedTokens int `json:"estimated_tokens"`
}

// CreateJobRequest represents a request to create a recurring job
type CreateJobRequest struct {
	Name               string `json:"name"`
	ProjectID          string `json:"project_id,omitempty"`
	ScheduleText       string `json:"schedule_text"` // Natural language schedule
	ScheduleCron       string `json:"schedule_cron,omitempty"`
	TaskPrompt         string `json:"task_prompt"`
	TaskPromptSource   string `json:"task_prompt_source,omitempty"` // "text" | "file"
	TaskPromptFile     string `json:"task_prompt_file,omitempty"`
	RunTarget          string `json:"run_target,omitempty"` // "agent"
	LaunchAgentID      string `json:"launch_agent_id,omitempty"`
	LaunchAgentName    string `json:"launch_agent_name,omitempty"`
	LaunchAgentRuntime string `json:"launch_agent_runtime,omitempty"`
	UnifiedAgentID     string `json:"unified_agent_id,omitempty"`
	DockerAgentID      string `json:"docker_agent_id,omitempty"`
	LLMProvider        string `json:"llm_provider,omitempty"`
	LLMModel           string `json:"llm_model,omitempty"`
	QueueSerial        *bool  `json:"queue_serial,omitempty"` // default true
	QueueName          string `json:"queue_name,omitempty"`
	GateTool           string `json:"gate_tool,omitempty"`
	GateParams         string `json:"gate_params,omitempty"`
	GateQuestion       string `json:"gate_question,omitempty"`
	Enabled            bool   `json:"enabled"`

	IgnoreResourceLimits bool `json:"ignore_resource_limits,omitempty"`
	JobTriggerFields
}

// UpdateJobRequest represents a request to update a recurring job
type UpdateJobRequest struct {
	Name               string  `json:"name"`
	ProjectID          *string `json:"project_id,omitempty"`
	ScheduleText       string  `json:"schedule_text"`
	ScheduleCron       string  `json:"schedule_cron,omitempty"`
	TaskPrompt         string  `json:"task_prompt"`
	TaskPromptSource   string  `json:"task_prompt_source,omitempty"` // "text" | "file"
	TaskPromptFile     string  `json:"task_prompt_file,omitempty"`
	RunTarget          string  `json:"run_target,omitempty"`
	LaunchAgentID      string  `json:"launch_agent_id,omitempty"`
	LaunchAgentName    string  `json:"launch_agent_name,omitempty"`
	LaunchAgentRuntime string  `json:"launch_agent_runtime,omitempty"`
	UnifiedAgentID     string  `json:"unified_agent_id,omitempty"`
	DockerAgentID      string  `json:"docker_agent_id,omitempty"`
	LLMProvider        *string `json:"llm_provider,omitempty"`
	LLMModel           string  `json:"llm_model,omitempty"`
	QueueSerial        *bool   `json:"queue_serial,omitempty"`
	QueueName          *string `json:"queue_name,omitempty"`
	GateTool           *string `json:"gate_tool,omitempty"`
	GateParams         *string `json:"gate_params,omitempty"`
	GateQuestion       *string `json:"gate_question,omitempty"`
	Enabled            *bool   `json:"enabled,omitempty"`

	IgnoreResourceLimits *bool `json:"ignore_resource_limits,omitempty"`
	JobTriggerUpdateFields
}

// JobResponse represents a recurring job response
type JobResponse struct {
	ID                 string     `json:"id"`
	ProjectID          string     `json:"project_id,omitempty"`
	Name               string     `json:"name"`
	ScheduleHuman      string     `json:"schedule_human"`
	ScheduleCron       string     `json:"schedule_cron"`
	TaskPrompt         string     `json:"task_prompt"`
	TaskPromptSource   string     `json:"task_prompt_source"`
	TaskPromptFile     string     `json:"task_prompt_file,omitempty"`
	RunTarget          string     `json:"run_target,omitempty"`
	LaunchAgentID      string     `json:"launch_agent_id,omitempty"`
	LaunchAgentName    string     `json:"launch_agent_name,omitempty"`
	LaunchAgentRuntime string     `json:"launch_agent_runtime,omitempty"`
	UnifiedAgentID     string     `json:"unified_agent_id,omitempty"`
	DockerAgentID      string     `json:"docker_agent_id,omitempty"`
	LLMProvider        string     `json:"llm_provider,omitempty"`
	LLMModel           string     `json:"llm_model,omitempty"`
	QueueSerial        bool       `json:"queue_serial"`
	QueueName          string     `json:"queue_name,omitempty"`
	GateTool           string     `json:"gate_tool,omitempty"`
	GateParams         string     `json:"gate_params,omitempty"`
	GateQuestion       string     `json:"gate_question,omitempty"`
	Enabled            bool       `json:"enabled"`
	LastRunAt          *time.Time `json:"last_run_at,omitempty"`
	NextRunAt          *time.Time `json:"next_run_at,omitempty"`
	QuotaWaitUntil     *time.Time `json:"quota_wait_until,omitempty"`
	QuotaWaitProvider  string     `json:"quota_wait_provider,omitempty"`
	Position           int        `json:"position"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`

	IgnoreResourceLimits bool `json:"ignore_resource_limits"`
	JobConfigStatus
	JobTriggerFields
	JobWebhookFields
}

type JobOrderRequest struct {
	ProjectID string   `json:"project_id"`
	JobIDs    []string `json:"job_ids"`
}

type SessionTemplateRequest struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	AgentID string `json:"agent_id"`
}

type SessionTemplateResponse struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Content   string    `json:"content"`
	AgentID   string    `json:"agent_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// JobExecutionResponse represents a job execution response
type JobExecutionResponse struct {
	ID         string     `json:"id"`
	JobID      string     `json:"job_id"`
	SessionID  string     `json:"session_id,omitempty"`
	Status     string     `json:"status"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type SettingsResponse struct {
	EffectiveProviderTransitionMode        string            `json:"effective_provider_transition_mode,omitempty"`
	Settings                               map[string]string `json:"settings"`
	CustomEnv                              map[string]string `json:"custom_env,omitempty"`
	DefaultSystemPrompt                    string            `json:"defaultSystemPrompt"`
	DefaultSystemPromptWithoutBuiltInTools string            `json:"defaultSystemPromptWithoutBuiltInTools"`
	DefaultPromptTemplates                 map[string]string `json:"defaultPromptTemplates"`
}

type UpdateSettingsRequest struct {
	Merge     bool               `json:"merge,omitempty"`
	Settings  map[string]string  `json:"settings"`
	CustomEnv *map[string]string `json:"custom_env,omitempty"`
}

type ProviderConfigResponse struct {
	Type                      string                                `json:"type"`
	DisplayName               string                                `json:"display_name"`
	DefaultURL                string                                `json:"default_url"`
	RequiresKey               bool                                  `json:"requires_key"`
	DefaultModel              string                                `json:"default_model"`
	ContextWindow             int                                   `json:"context_window"`
	IsActive                  bool                                  `json:"is_active"`
	Configured                bool                                  `json:"configured"`
	HasAPIKey                 bool                                  `json:"has_api_key"`
	BaseURL                   string                                `json:"base_url"`
	Model                     string                                `json:"model"`
	PromptCacheRetention      string                                `json:"prompt_cache_retention,omitempty"`
	PromptCacheKey            string                                `json:"prompt_cache_key,omitempty"`
	ReasoningEffort           string                                `json:"reasoning_effort,omitempty"`
	TextVerbosity             string                                `json:"text_verbosity,omitempty"`
	ServiceTier               string                                `json:"service_tier,omitempty"`
	MaxTokens                 int                                   `json:"max_tokens,omitempty"`
	StatefulResponses         bool                                  `json:"stateful_responses,omitempty"`
	MinBalancePercent         int                                   `json:"min_balance_percent"`
	ProxyManaged              bool                                  `json:"proxy_managed"`
	ProxyBaseURL              string                                `json:"proxy_base_url,omitempty"`
	FallbackChain             []config.FallbackChainNode            `json:"fallback_chain,omitempty"`
	FallbackEffortChains      map[string][]config.FallbackChainNode `json:"fallback_effort_chains,omitempty"`
	RouterProvider            string                                `json:"router_provider,omitempty"`
	RouterModel               string                                `json:"router_model,omitempty"`
	RouterReasoningEffort     string                                `json:"router_reasoning_effort,omitempty"`
	RouterRules               []config.RouterRule                   `json:"router_rules,omitempty"`
	RouterIgnoreUsage         bool                                  `json:"router_ignore_usage,omitempty"`
	BinaryPath                string                                `json:"binary_path,omitempty"`
	ConfigDir                 string                                `json:"config_dir,omitempty"`
	HomePath                  string                                `json:"home_path,omitempty"`
	EnvOverrides              map[string]string                     `json:"env_overrides,omitempty"`
	SensitiveSecretKeys       []string                              `json:"sensitive_secret_keys,omitempty"`
	AuthMode                  string                                `json:"auth_mode,omitempty"`
	AntigravityInstalled      bool                                  `json:"antigravity_installed,omitempty"`
	AntigravityInstallCommand string                                `json:"antigravity_install_command,omitempty"`
	HelperOnly                bool                                  `json:"helper_only,omitempty"`
	ChromeNano                *ChromeNanoStatusResponse             `json:"chrome_nano,omitempty"`
}

type ProviderUsageResponse struct {
	Provider      string             `json:"provider"`
	Status        string             `json:"status"`
	UsageLeftText string             `json:"usage_left_text"`
	UsageBars     []ProviderUsageBar `json:"usage_bars,omitempty"`
	Source        string             `json:"source,omitempty"`
	CheckedAt     string             `json:"checked_at,omitempty"`
	Refreshable   bool               `json:"refreshable"`
	Error         string             `json:"error,omitempty"`
	// MinBalancePercent is the effective weekly reserve (percent left, 0..100) that
	// the fallback skipper enforces on long-term bars. Clients draw it as a stop line.
	MinBalancePercent int `json:"min_balance_percent"`
}

type ProviderUsageBar struct {
	Label       string `json:"label"`
	UsedPercent int    `json:"used_percent"`
	LeftPercent int    `json:"left_percent"`
	ResetText   string `json:"reset_text,omitempty"`
	Status      string `json:"status,omitempty"`
	// ResetsAt (RFC3339) and WindowSeconds describe the budget window so clients
	// can derive the window start and project usage pace. Empty for open-ended
	// budgets such as prepaid credits.
	ResetsAt      string `json:"resets_at,omitempty"`
	WindowSeconds int64  `json:"window_seconds,omitempty"`
	// LongTerm marks weekly/billing-cycle budgets so clients style them apart from short-term windows.
	LongTerm   bool     `json:"long_term,omitempty"`
	ModelScope []string `json:"model_scope,omitempty"`
}

type UpdateProviderRequest struct {
	Name                  *string                                `json:"name,omitempty"`
	APIKey                *string                                `json:"api_key,omitempty"`
	BaseURL               *string                                `json:"base_url,omitempty"`
	Model                 *string                                `json:"model,omitempty"`
	PromptCacheRetention  *string                                `json:"prompt_cache_retention,omitempty"`
	PromptCacheKey        *string                                `json:"prompt_cache_key,omitempty"`
	ReasoningEffort       *string                                `json:"reasoning_effort,omitempty"`
	TextVerbosity         *string                                `json:"text_verbosity,omitempty"`
	ServiceTier           *string                                `json:"service_tier,omitempty"`
	MaxTokens             *int                                   `json:"max_tokens,omitempty"`
	StatefulResponses     *bool                                  `json:"stateful_responses,omitempty"`
	MinBalancePercent     *int                                   `json:"min_balance_percent,omitempty"`
	FallbackChain         *[]config.FallbackChainNode            `json:"fallback_chain,omitempty"`
	FallbackEffortChains  *map[string][]config.FallbackChainNode `json:"fallback_effort_chains,omitempty"`
	RouterProvider        *string                                `json:"router_provider,omitempty"`
	RouterModel           *string                                `json:"router_model,omitempty"`
	RouterReasoningEffort *string                                `json:"router_reasoning_effort,omitempty"`
	RouterRules           *[]config.RouterRule                   `json:"router_rules,omitempty"`
	RouterIgnoreUsage     *bool                                  `json:"router_ignore_usage,omitempty"`
	Active                *bool                                  `json:"active,omitempty"`
	AuthMode              *string                                `json:"auth_mode,omitempty"`
}

type SetActiveProviderRequest struct {
	Provider string `json:"provider"`
}

type CreateFallbackAggregateRequest struct {
	Name          string                     `json:"name"`
	FallbackChain []config.FallbackChainNode `json:"fallback_chain"`
	Active        bool                       `json:"active,omitempty"`
}

type ClaudeInstanceConfigRequest struct {
	BinaryPath       *string            `json:"binary_path,omitempty"`
	ConfigDir        *string            `json:"config_dir,omitempty"`
	HomePath         *string            `json:"home_path,omitempty"`
	EnvOverrides     *map[string]string `json:"env_overrides,omitempty"`
	SensitiveSecrets *map[string]string `json:"sensitive_secrets,omitempty"`
}

type CreateClaudeInstanceRequest struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Model  *string `json:"model,omitempty"`
	Active bool    `json:"active,omitempty"`
	ClaudeInstanceConfigRequest
}

type UpdateClaudeInstanceRequest struct {
	Name              *string `json:"name,omitempty"`
	Model             *string `json:"model,omitempty"`
	Active            *bool   `json:"active,omitempty"`
	MinBalancePercent *int    `json:"min_balance_percent,omitempty"`
	ClaudeInstanceConfigRequest
}

type ListProviderModelsResponse struct {
	Models []string `json:"models"`
	// ContextWindows maps model id to its API-reported context window (tokens), when known.
	ContextWindows   map[string]int      `json:"context_windows,omitempty"`
	ReasoningEfforts map[string][]string `json:"reasoning_efforts,omitempty"`
}

type UpdateSessionProjectRequest struct {
	ProjectID *string `json:"project_id"`
}

type UpdateSessionTitleRequest struct {
	Title string `json:"title"`
}

type UpdateSessionProviderRequest struct {
	Provider string  `json:"provider"`
	Model    *string `json:"model,omitempty"`
}

type UpdateSessionNeedsFeedbackRequest struct {
	NeedsFeedback bool `json:"needs_feedback"`
}

type ProjectResponse struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Folder      *string           `json:"folder,omitempty"`
	Settings    map[string]string `json:"settings"`
	URLPatterns []string          `json:"url_patterns"`
	IsSystem    bool              `json:"is_system"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

type CreateProjectRequest struct {
	Name          string            `json:"name"`
	Folder        *string           `json:"folder,omitempty"`
	RepositoryURL string            `json:"repository_url,omitempty"`
	Settings      map[string]string `json:"settings,omitempty"`
	URLPatterns   []string          `json:"url_patterns,omitempty"`
}

type UpdateProjectRequest struct {
	Name        *string            `json:"name,omitempty"`
	Folder      *string            `json:"folder,omitempty"`
	Settings    *map[string]string `json:"settings,omitempty"`
	URLPatterns *[]string          `json:"url_patterns,omitempty"`
}

type ProjectDatabaseResponse struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	Name        string    `json:"name"`
	Engine      string    `json:"engine"`
	DSN         string    `json:"dsn"`
	Environment string    `json:"environment"`
	IsReadOnly  bool      `json:"is_read_only"`
	Schema      string    `json:"schema"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type CreateProjectDatabaseRequest struct {
	Name        string `json:"name"`
	Engine      string `json:"engine"`
	DSN         string `json:"dsn"`
	Environment string `json:"environment"`
	IsReadOnly  bool   `json:"is_read_only"`
	Schema      string `json:"schema"`
}

type UpdateProjectDatabaseRequest struct {
	Name        *string `json:"name,omitempty"`
	Engine      *string `json:"engine,omitempty"`
	DSN         *string `json:"dsn,omitempty"`
	Environment *string `json:"environment,omitempty"`
	IsReadOnly  *bool   `json:"is_read_only,omitempty"`
	Schema      *string `json:"schema,omitempty"`
}

type ProjectDatabaseTableResponse struct {
	Name string `json:"name"`
}

type ProjectDatabaseTableColumnResponse struct {
	Name         string                                     `json:"name"`
	DataType     string                                     `json:"data_type"`
	IsPrimaryKey bool                                       `json:"is_primary_key"`
	IsNullable   bool                                       `json:"is_nullable"`
	ForeignKeys  []ProjectDatabaseColumnAnalyticsForeignKey `json:"foreign_keys"`
}

type ProjectDatabaseUpdateCellRequest struct {
	Column     string            `json:"column"`
	Value      *string           `json:"value"`
	PrimaryKey map[string]string `json:"primary_key"`
}

type ProjectDatabaseUpdateCellResponse struct {
	Query        string `json:"query"`
	RowsAffected int64  `json:"rows_affected"`
}

type ProjectDatabaseDataRequest struct {
	Query  string `json:"query"` // Raw query, or we can use specific pagination args for read-only table view
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type ProjectDatabaseColumnAnalyticsResponse struct {
	Table              string                                     `json:"table"`
	Column             string                                     `json:"column"`
	TotalRowCount      int64                                      `json:"total_row_count"`
	DistinctCount      int64                                      `json:"distinct_count"`
	NullCount          int64                                      `json:"null_count"`
	TopValues          []ProjectDatabaseColumnAnalyticsValue      `json:"top_values"`
	TopValuesTruncated bool                                       `json:"top_values_truncated"`
	ForeignKeys        []ProjectDatabaseColumnAnalyticsForeignKey `json:"foreign_keys"`
}

type ProjectDatabaseColumnAnalyticsValue struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

type ProjectDatabaseColumnAnalyticsForeignKey struct {
	ConstraintName   string `json:"constraint_name,omitempty"`
	ReferencedTable  string `json:"referenced_table"`
	ReferencedColumn string `json:"referenced_column"`
}

// ProviderTestResponse represents the response from testing a provider
type ProviderTestResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// ProviderTestResult represents the test result for a single provider
type ProviderTestResult struct {
	Provider string `json:"provider"`
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Duration int64  `json:"duration_ms"`
}

type MessagePagePayload struct {
	HasMore       bool   `json:"has_more"`
	BeforeMessage string `json:"before_message,omitempty"`
}

// DiagnoseProjectDatabaseRequest is the payload for checking a connection before saving.
type DiagnoseProjectDatabaseRequest struct {
	Engine string `json:"engine"`
	DSN    string `json:"dsn"`
}
