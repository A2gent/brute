package agent

import (
	"context"
	"time"

	"github.com/A2gent/brute/internal/contextcompress"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/promptcache"
	"github.com/A2gent/brute/internal/session"
)

// Config holds agent configuration
type Config struct {
	TransitionMode          string
	ResolveTransitionTarget func(*session.Session, session.ProviderEndpoint) (llm.Client, int, error)
	// PrepareContext lets the host attach per-session values (e.g. the
	// integration scope) to the context every tool call receives.
	PrepareContext func(context.Context, *session.Session) context.Context
	// HasNativeTools reports config-dependent providers (e.g. Google in
	// Antigravity mode) whose CLI runs its own tools outside the manager guard.
	HasNativeTools           func(provider string) bool
	Name                     string
	Description              string
	Provider                 string
	Model                    string
	ReasoningEffort          string
	DefaultReasoningEffort   func(provider string) string
	SystemPrompt             string
	SystemPromptForTools     func(*session.Session, []llm.ToolDefinition) string
	ReadOnlyExtraTools       []string
	Temperature              float64
	MaxSteps                 int
	ContextWindow            int
	CompactionTriggerPercent float64
	CompactionPrompt         string
	UsePreviousResponse      bool
	UseProviderSession       bool
	ProviderSessionIdentity  string
	ToolResultMaxTokens      int
	ScreenshotKeepLatest     int
	ScreenshotGate           *ScreenshotGate
	// RelevanceGate is nil unless Jev admission gating is enabled and credentialed.
	RelevanceGate *contextcompress.RelevanceGate
	// ToolSelector is nil unless Jev tool-group selection is enabled and credentialed.
	ToolSelector            *ToolSelector
	StallDetector           *StallDetector
	CompressToolResults     bool
	PersistRuntimeReasoning bool
	// PromptCachePolicy resolves the provider prompt-cache lifetime with host
	// configuration (retention); nil uses the built-in defaults.
	PromptCachePolicy func(provider, model string, observedTTL time.Duration) (promptcache.Policy, bool)
}

// EventType is emitted while the agent executes a run.
type EventType string

const (
	EventProviderTransition EventType = "provider_transition"
	EventAssistantDelta     EventType = "assistant_delta"
	EventStepCompleted      EventType = "step_completed"
	EventToolExecuting      EventType = "tool_executing"
	EventToolProgress       EventType = "tool_progress"
	EventToolCompleted      EventType = "tool_completed"
	EventProviderTrace      EventType = "provider_trace"
	EventLLMRuntime         EventType = "llm_runtime"
	EventUsage              EventType = "usage"
)

const (
	envCompactionTriggerPercent = "AAGENT_CONTEXT_COMPACTION_TRIGGER_PERCENT"
	envCompactionPrompt         = "AAGENT_CONTEXT_COMPACTION_PROMPT"
	envSystemPrompt             = "AAGENT_SYSTEM_PROMPT"
	envSystemPromptAppend       = "AAGENT_SYSTEM_PROMPT_APPEND"
	envCompressToolResults      = "A2GENT_TOOL_RESULT_COMPRESSION_ENABLED"
)

const (
	metadataTotalInputTokens        = "total_input_tokens"
	metadataTotalOutputTokens       = "total_output_tokens"
	metadataProvisionalOutputTokens = "provisional_output_tokens"
	metadataProvisionalInputTokens  = "provisional_input_tokens"
	metadataProvisionalCachedTokens = "provisional_cached_input_tokens"
	metadataProvisionalBilledTokens = "provisional_billed_input_tokens"
	metadataTotalCachedTokens       = "total_cached_input_tokens"
	metadataTotalReasoningTokens    = "total_reasoning_tokens"
	// Billed totals sum the raw per-request input as charged by the provider,
	// unlike total_input_tokens which only tracks context-growth deltas.
	metadataBilledInputTokens              = "billed_input_tokens"
	metadataBilledCachedInputTokens        = "billed_cached_input_tokens"
	metadataCurrentContextTokens           = "current_context_tokens"
	metadataContextWindow                  = "context_window"
	metadataCompactionCount                = "compaction_count"
	metadataLastCompactionAt               = "last_compaction_at"
	metadataLastResponseID                 = "last_response_id"
	metadataProviderSessionCursor          = "provider_session_cursor"
	metadataProviderSessionIdentity        = "provider_session_identity"
	metadataLastLLMRequestAt               = "last_llm_request_at"
	metadataLastLLMProvider                = "last_llm_provider"
	metadataLastLLMModel                   = "last_llm_model"
	metadataLastLLMInputTokens             = "last_llm_input_tokens"
	metadataLastLLMCachedInputTokens       = "last_llm_cached_input_tokens"
	metadataLastLLMCacheTTLSeconds         = promptcache.MetadataCacheTTLSeconds
	messageMetadataCompaction              = "context_compaction"
	messageMetadataLLMUsage                = "llm_usage"
	messageMetadataReasoningItems          = "reasoning_items"
	messageMetadataResponseID              = "response_id"
	messageMetadataProviderSessionCursor   = "provider_session_cursor"
	messageMetadataProviderSessionIdentity = "provider_session_identity"
	toolMetadataExternalWait               = "external_wait"
	defaultCompactionTriggerPct            = 80.0
	emptyFinalResponseMaxRetries           = 1
	emptyFinalResponseRetryPrompt          = `The previous model response was empty and contained no tool calls. Produce a concise final response for the user now.

Summarize what was done, mention verification or blockers, and do not paste raw tool output. Call another tool only if it is truly required to complete the answer.`
	stepLimitWarningThreshold = 3
	stepLimitWarningPrompt    = `A2gent is close to its maximum tool-step budget: %d tool-call turn(s) remain including this one.

Prefer finishing with a final answer as soon as you have enough evidence. Only call tools that are strictly necessary to complete the user's task.`
	stepLimitFinalizationPrompt = `A2gent has reached its maximum tool-step budget. Produce the final response now without calling tools.

Summarize what was changed or learned, mention verification results or blockers, and say plainly if anything remains incomplete. Do not call tools, inspect files, or ask to continue unless user input is required.`
	defaultCompactionPrompt = `You are compacting a coding-agent conversation because context usage is high.

Create a concise continuation summary that lets the agent continue work in a fresh context window.

Output format:
1) Goal
2) Progress so far
3) Important decisions and constraints
4) Open issues / next actions

Rules:
- Preserve critical technical details (paths, APIs, errors, constraints).
- Do not invent facts.
- Keep it compact and actionable.`
)

type compactionConfig struct {
	Enabled        bool
	ContextWindow  int
	TriggerPercent float64
	Prompt         string
}

// Event describes a streaming update from the agent.
type Event struct {
	Transition   *session.ProviderTransition
	Provenance   *llm.Provenance
	Type         EventType
	TurnID       string
	Step         int
	Delta        string
	ToolCalls    []ToolCallEvent // Populated for EventToolExecuting
	ToolProgress *ToolProgressEvent
	ToolResult   *ToolResultEvent // Populated for EventToolCompleted (single result)
	Provider     *ProviderTraceEvent
	Runtime      *llm.StreamEvent // Populated for EventLLMRuntime
	Usage        llm.TokenUsage   // Cumulative run usage, populated for EventUsage
}

// ToolCallEvent represents a tool call being executed.
type ToolCallEvent struct {
	ID               string
	Name             string
	Input            string // JSON string
	ThoughtSignature string
}

// ToolResultEvent represents the result of a tool execution.
type ToolResultEvent struct {
	ToolCallID string
	Name       string
	Content    string
	IsError    bool
	DurationMs int64
}

type ToolProgressEvent struct {
	ToolCallID string
	ToolName   string
	Status     string
	Content    string
	Metadata   map[string]interface{}
}

type ProviderTraceEvent struct {
	Provider      string
	Model         string
	Attempt       int
	MaxAttempts   int
	NodeIndex     int
	TotalNodes    int
	Phase         string
	Reason        string
	FallbackTo    string
	FallbackModel string
	Recovered     bool
}
