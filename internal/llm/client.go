package llm

import (
	"context"
	"encoding/json"
)

// Client defines the interface for LLM providers
type Client interface {
	Chat(ctx context.Context, request *ChatRequest) (*ChatResponse, error)
}

// StreamingClient defines optional streaming support for LLM providers.
type StreamingClient interface {
	ChatStream(ctx context.Context, request *ChatRequest, onEvent func(StreamEvent) error) (*ChatResponse, error)
}

// ChatRequest represents a chat completion request
type ChatRequest struct {
	Model                 string
	Messages              []Message
	Tools                 []ToolDefinition
	Temperature           float64
	MaxTokens             int
	SystemPrompt          string
	SessionID             string
	PromptCacheKey        string
	PreviousResponseID    string
	ProviderSessionCursor string
	// FullMessages rebuilds the transcript without the ProviderSessionCursor cut.
	// Set only when a cursor is bound; providers call it when the resumable
	// session turns out to be unusable and they must start a fresh one.
	FullMessages    func() []Message `json:"-"`
	Store           bool
	ReasoningEffort string
	TextVerbosity   string
	ServiceTier     string
	// JSONSchema requests schema-constrained output from OpenAI-compatible providers
	// (response_format json_schema). Providers without structured output ignore it.
	JSONSchema map[string]any
}

// Message represents a chat message
type Message struct {
	Role           string            `json:"role"` // "user", "assistant", "tool"
	Content        string            `json:"content"`
	Images         []Image           `json:"images,omitempty"`
	ToolCalls      []ToolCall        `json:"tool_calls,omitempty"`
	ToolResults    []ToolResult      `json:"tool_results,omitempty"`
	ReasoningItems []json.RawMessage `json:"reasoning_items,omitempty"`
}

// Image represents an image attachment passed to/from an LLM.
type Image struct {
	Name       string `json:"name,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	DataBase64 string `json:"data_base64,omitempty"`
	URL        string `json:"url,omitempty"`
}

// ToolCall represents a tool invocation
type ToolCall struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Input            string `json:"input"`                       // JSON string
	ThoughtSignature string `json:"thought_signature,omitempty"` // Gemini-specific field
}

// ToolResult represents a tool result
type ToolResult struct {
	ToolCallID string                 `json:"tool_call_id"`
	Content    string                 `json:"content"`
	IsError    bool                   `json:"is_error,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	Name       string                 `json:"name,omitempty"` // Tool name (required by Gemini)
	DurationMs int64                  `json:"duration_ms"`
}

// ToolDefinition defines a tool for the LLM
type ToolDefinition struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

// ChatResponse represents a chat completion response
type ChatResponse struct {
	// Model is the actual model reported by the transport, when available.
	Model      string
	Provenance *Provenance
	// TimingMetadata contains provider transport milestones, merged into assistant metadata.
	TimingMetadata        map[string]interface{}
	Content               string
	Images                []Image
	ToolCalls             []ToolCall
	Usage                 TokenUsage
	StopReason            string
	ResponseID            string
	ReasoningItems        []json.RawMessage
	ProviderSessionCursor string
}

// StreamEventType is the type of a streaming event.
type StreamEventType string

const (
	StreamEventContentDelta       StreamEventType = "content_delta"
	StreamEventReasoningDelta     StreamEventType = "reasoning_delta"
	StreamEventToolCallDelta      StreamEventType = "tool_call_delta"
	StreamEventToolStarted        StreamEventType = "tool_started"
	StreamEventToolUpdated        StreamEventType = "tool_updated"
	StreamEventToolInputCompleted StreamEventType = "tool_input_completed"
	StreamEventToolCompleted      StreamEventType = "tool_completed"
	StreamEventToolOutput         StreamEventType = "tool_output"
	StreamEventCost               StreamEventType = "cost"
	StreamEventRuntimeWarning     StreamEventType = "runtime_warning"
	StreamEventUsage              StreamEventType = "usage"
	StreamEventProviderTrace      StreamEventType = "provider_trace"
	StreamEventProviderSession    StreamEventType = "provider_session"
)

// StreamEvent is emitted during a streaming LLM response.
type StreamEvent struct {
	Provenance *Provenance
	Type       StreamEventType

	ContentDelta   string
	ReasoningDelta string

	ToolCallIndex            int
	ToolCallID               string
	ToolCallName             string
	ToolInputDelta           string
	ToolCallThoughtSignature string
	ToolOutput               string
	ToolIsError              bool
	ToolDurationMS           *int64
	ToolStartedAt            string

	TotalCostUSD  float64
	DurationMS    int64
	DurationAPIMS int64
	NumTurns      int

	RuntimeStatus  string
	RuntimeWarning string

	ProviderSessionCursor   string
	ProviderSessionCaughtUp bool

	Usage TokenUsage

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

// TokenUsage tracks token consumption
type TokenUsage struct {
	// ContextTokens is the latest request's input when InputTokens aggregates
	// multiple provider-managed turns (Claude CLI). Zero uses InputTokens;
	// a negative value means the provider did not expose the latest turn.
	ContextTokens     int
	InputTokens       int
	OutputTokens      int
	CachedInputTokens int
	ReasoningTokens   int
	// CacheTTLSeconds is the prompt-cache lifetime the provider reported for
	// written entries (Claude: 300 or 3600); zero when not reported.
	CacheTTLSeconds int
}
