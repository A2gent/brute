package session

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/imagefiles"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/storage"
	"github.com/google/uuid"
)

// Status represents the session status
type Status string

const (
	StatusQueued          Status = "queued" // Session created but not started
	StatusRunning         Status = "running"
	StatusPaused          Status = "paused"
	StatusWaitingExternal Status = "waiting_external" // Agent is waiting for an external webhook/tool callback
	StatusInputRequired   Status = "input_required"   // Agent is waiting for user input
	StatusCompleted       Status = "completed"
	StatusFailed          Status = "failed"
	StatusDismissed       Status = "dismissed"
)

// Session represents an agent session
type Session struct {
	// Changed historical messages are explicitly included in incremental saves.
	dirtyMessageIDs map[string]bool
	messagesPartial bool
	ID              string                 `json:"id"`
	AgentID         string                 `json:"agent_id"`
	ParentID        *string                `json:"parent_id,omitempty"`
	JobID           *string                `json:"job_id,omitempty"` // Associated recurring job
	ProjectID       *string                `json:"project_id,omitempty"`
	Title           string                 `json:"title"`
	Summary         string                 `json:"summary,omitempty"`
	Status          Status                 `json:"status"`
	Messages        []Message              `json:"messages"`
	Metadata        map[string]interface{} `json:"metadata,omitempty"`
	TaskProgress    string                 `json:"task_progress,omitempty"` // Temporary task planning and progress tracking
	ToolCallCount   int                    `json:"-"`
	CreatedAt       time.Time              `json:"created_at"`
	UpdatedAt       time.Time              `json:"updated_at"`
}

// MessageLLMContentKey in a user message's metadata replaces Content in model requests only.
// Agent.Run ignores its task argument, so this is how a channel keeps a short visible request
// while the model also receives context. Compaction and provider handoff summaries read Content
// on purpose: untrusted context must not be rewritten into a summary that loses its delimiters.
const MessageLLMContentKey = "llm_content"

// Message represents a conversation message
type Message struct {
	Provenance  *llm.Provenance        `json:"provenance,omitempty"`
	ID          string                 `json:"id"`
	Role        string                 `json:"role"` // "user", "assistant", "tool"
	Content     string                 `json:"content"`
	Images      []ImageAttachment      `json:"images,omitempty"`
	ToolCalls   []ToolCall             `json:"tool_calls,omitempty"`
	ToolResults []ToolResult           `json:"tool_results,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	Timestamp   time.Time              `json:"timestamp"`
}

// ImageAttachment represents an image attached to a user/assistant message.
type ImageAttachment = imagefiles.Attachment

// ToolCall represents a tool invocation request
type ToolCall struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Input            json.RawMessage `json:"input"`
	ThoughtSignature string          `json:"thought_signature,omitempty"` // Gemini-specific
}

// ToolResult represents the result of a tool execution
type ToolResult struct {
	ToolCallID string                 `json:"tool_call_id"`
	Content    string                 `json:"content"`
	IsError    bool                   `json:"is_error,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	Name       string                 `json:"name,omitempty"` // Tool name (required by Gemini)
	DurationMs int64                  `json:"duration_ms"`
}

// New creates a new session
func New(agentID string) *Session {
	return NewWithStatus(agentID, StatusRunning)
}

// NewWithStatus creates a new session with a specific status
func NewWithStatus(agentID string, status Status) *Session {
	now := time.Now()
	return &Session{
		ID:        uuid.New().String(),
		AgentID:   agentID,
		Status:    status,
		Messages:  make([]Message, 0),
		Metadata:  make(map[string]interface{}),
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// NewQueued creates a new queued session (not started)
func NewQueued(agentID string) *Session {
	return NewWithStatus(agentID, StatusQueued)
}

// NewWithParent creates a new sub-session with a parent
func NewWithParent(agentID string, parentID string) *Session {
	sess := New(agentID)
	sess.ParentID = &parentID
	return sess
}

// NewWithJob creates a new session associated with a recurring job
func NewWithJob(agentID string, jobID string) *Session {
	sess := New(agentID)
	sess.JobID = &jobID
	return sess
}

func (s *Session) HasAssistantMessage() bool {
	if s == nil {
		return false
	}
	for _, msg := range s.Messages {
		if strings.EqualFold(strings.TrimSpace(msg.Role), "assistant") {
			return true
		}
	}
	return false
}

// AddMessage adds a message to the session
func (s *Session) AddMessage(msg Message) {
	if msg.Provenance == nil {
		msg.Provenance = provenanceFromMetadata(msg.Metadata)
	} else {
		msg.Provenance = llm.NewProvenance(msg.Provenance.Provider, msg.Provenance.Model)
	}
	msg.Metadata = metadataWithProvenance(msg.Metadata, msg.Provenance)
	if msg.ID == "" {
		msg.ID = uuid.New().String()
	}
	if msg.Timestamp.IsZero() {
		msg.Timestamp = time.Now()
	}
	s.Messages = append(s.Messages, msg)
	s.UpdatedAt = time.Now()
}

// AddUserMessage adds a user message
func (s *Session) AddUserMessage(content string) {
	s.AddUserMessageWithImages(content, nil)
}

// AddUserMessageWithImages adds a user message with optional image attachments.
func (s *Session) AddUserMessageWithImages(content string, images []ImageAttachment) {
	s.AddUserMessageWithImagesAndMetadata(content, images, nil)
}

// AddUserMessageWithImagesAndMetadata adds a user-role message with optional images and metadata.
// The role remains "user" because LLM providers expect delegated tasks as user input, but
// metadata lets the UI distinguish real user text from internal handoffs.
func (s *Session) AddUserMessageWithImagesAndMetadata(content string, images []ImageAttachment, metadata map[string]interface{}) {
	if s.Title == "" {
		title := titleFromFirstPrompt(content)
		if title == "" && len(images) > 0 {
			title = "Image request"
		}
		s.SetTitle(title)
	}
	if s.Summary == "" {
		summary := SummaryFromContent(content)
		if summary == "" && len(images) > 0 {
			summary = "Image request"
		}
		s.SetSummary(summary)
	}

	s.AddMessage(Message{
		Role:     "user",
		Content:  content,
		Images:   images,
		Metadata: metadata,
	})
}

func titleFromFirstPrompt(prompt string) string {
	normalized := strings.Join(strings.Fields(strings.TrimSpace(prompt)), " ")
	if normalized == "" {
		return ""
	}

	const maxTitleLength = 60
	runes := []rune(normalized)
	if len(runes) <= maxTitleLength {
		return normalized
	}

	return string(runes[:maxTitleLength-3]) + "..."
}

// AddAssistantMessage adds an assistant message
func (s *Session) AddAssistantMessage(content string, toolCalls []ToolCall) {
	s.AddAssistantMessageWithImagesAndMetadata(content, nil, toolCalls, nil)
}

// AddAssistantMessageWithMetadata adds an assistant message with optional metadata.
func (s *Session) AddAssistantMessageWithMetadata(content string, toolCalls []ToolCall, metadata map[string]interface{}) {
	s.AddAssistantMessageWithImagesAndMetadata(content, nil, toolCalls, metadata)
}

// AddAssistantMessageWithImagesAndMetadata adds an assistant message with optional images and metadata.
func (s *Session) AddAssistantMessageWithImagesAndMetadata(content string, images []ImageAttachment, toolCalls []ToolCall, metadata map[string]interface{}) {
	s.AddMessage(Message{
		Role:      "assistant",
		Content:   content,
		Images:    images,
		ToolCalls: toolCalls,
		Metadata:  metadata,
	})
}

// AddToolResult adds tool results
func (s *Session) AddToolResult(results []ToolResult) {
	s.AddMessage(Message{
		Role:        "tool",
		ToolResults: results,
	})
}

// GetLastMessage returns the last message
func (s *Session) GetLastMessage() *Message {
	if len(s.Messages) == 0 {
		return nil
	}
	return &s.Messages[len(s.Messages)-1]
}

const IgnoreResourceLimitsKey = "ignore_resource_limits"

// SetStatus updates the session status
func (s *Session) SetStatus(status Status) {
	s.Status = status
	// Leaving the queue ends the first-run resource exemption, so later chat turns obey limits.
	if status != StatusQueued {
		delete(s.Metadata, IgnoreResourceLimitsKey)
	}
	s.UpdatedAt = time.Now()
}

// SetTitle sets the session title
func (s *Session) SetTitle(title string) {
	s.Title = title
	s.UpdatedAt = time.Now()
}

// SetSummary sets the concise one-sentence session summary shown in dense lists.
func (s *Session) SetSummary(summary string) {
	s.Summary = summary
	s.UpdatedAt = time.Now()
}

// ToStorage converts to storage format
func messageToStorage(m Message) storage.Message {
	toolCalls, _ := json.Marshal(m.ToolCalls)
	toolResults, _ := json.Marshal(m.ToolResults)
	return storage.Message{ID: m.ID, Role: m.Role, Content: m.Content, ToolCalls: toolCalls, ToolResults: toolResults, Metadata: metadataWithImages(metadataWithProvenance(m.Metadata, m.Provenance), m.Images), Timestamp: m.Timestamp}
}

func (s *Session) MarkMessageChanged(id string) {
	if s.dirtyMessageIDs == nil {
		s.dirtyMessageIDs = make(map[string]bool)
	}
	s.dirtyMessageIDs[id] = true
	s.UpdatedAt = time.Now()
}

func (s *Session) ToStorage() *storage.Session {
	row := s.storageState()
	row.Messages = make([]storage.Message, len(s.Messages))
	for i, message := range s.Messages {
		row.Messages[i] = messageToStorage(message)
	}
	return row
}

func (s *Session) storageState() *storage.Session {
	return &storage.Session{
		ID:           s.ID,
		AgentID:      s.AgentID,
		ParentID:     s.ParentID,
		JobID:        s.JobID,
		ProjectID:    s.ProjectID,
		Title:        s.Title,
		Summary:      s.Summary,
		Status:       string(s.Status),
		Metadata:     s.Metadata,
		TaskProgress: s.TaskProgress,
		CreatedAt:    s.CreatedAt,
		UpdatedAt:    s.UpdatedAt,

		MessagesPartial: s.messagesPartial,
	}
}

func (s *Session) ToolCallTotal() int {
	if s.messagesPartial {
		return s.ToolCallCount
	}
	total := 0
	for _, msg := range s.Messages {
		total += len(msg.ToolCalls)
		switch tools := msg.Metadata["runtime_tools"].(type) {
		case map[string]interface{}:
			total += len(tools)
		case map[string]map[string]interface{}:
			total += len(tools)
		}
	}
	return total
}

// FromStorage creates a Session from storage format
func FromStorage(ss *storage.Session) *Session {
	messages := make([]Message, len(ss.Messages))
	for i, m := range ss.Messages {
		var toolCalls []ToolCall
		var toolResults []ToolResult
		images := extractImagesFromMetadata(m.Metadata)
		metadata := stripImagesFromMetadata(m.Metadata)
		json.Unmarshal(m.ToolCalls, &toolCalls)
		json.Unmarshal(m.ToolResults, &toolResults)

		messages[i] = Message{
			Provenance:  provenanceFromMetadata(metadata),
			ID:          m.ID,
			Role:        m.Role,
			Content:     m.Content,
			Images:      images,
			ToolCalls:   toolCalls,
			ToolResults: toolResults,
			Metadata:    metadata,
			Timestamp:   m.Timestamp,
		}
	}

	return &Session{
		ID:            ss.ID,
		AgentID:       ss.AgentID,
		ParentID:      ss.ParentID,
		JobID:         ss.JobID,
		ProjectID:     ss.ProjectID,
		Title:         ss.Title,
		Summary:       ss.Summary,
		Status:        Status(ss.Status),
		Messages:      messages,
		Metadata:      ss.Metadata,
		TaskProgress:  ss.TaskProgress,
		ToolCallCount: ss.ToolCallCount,
		CreatedAt:     ss.CreatedAt,
		UpdatedAt:     ss.UpdatedAt,

		messagesPartial: ss.MessagesPartial,
	}
}

const messageImagesMetadataKey = "images"

func metadataWithImages(metadata map[string]interface{}, images []ImageAttachment) map[string]interface{} {
	if len(images) == 0 {
		return metadata
	}
	next := cloneMetadata(metadata)
	next[messageImagesMetadataKey] = images
	return next
}

func extractImagesFromMetadata(metadata map[string]interface{}) []ImageAttachment {
	if len(metadata) == 0 {
		return nil
	}
	raw, ok := metadata[messageImagesMetadataKey]
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var images []ImageAttachment
	if err := json.Unmarshal(encoded, &images); err != nil {
		return nil
	}
	return images
}

func cloneMetadata(metadata map[string]interface{}) map[string]interface{} {
	if len(metadata) == 0 {
		return map[string]interface{}{}
	}
	next := make(map[string]interface{}, len(metadata))
	for k, v := range metadata {
		next[k] = v
	}
	return next
}

func stripImagesFromMetadata(metadata map[string]interface{}) map[string]interface{} {
	if len(metadata) == 0 {
		return metadata
	}
	next := cloneMetadata(metadata)
	delete(next, messageImagesMetadataKey)
	return next
}
