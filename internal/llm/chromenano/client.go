package chromenano

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/A2gent/brute/internal/llm"
)

const (
	ActionAvailability = "nano_availability"
	ActionDownload     = "nano_download"
	ActionPrompt       = "nano_prompt"
	ActionAbort        = "nano_abort"
)

const (
	AvailabilityAvailable    = "available"
	AvailabilityDownloadable = "downloadable"
	AvailabilityDownloading  = "downloading"
	AvailabilityUnavailable  = "unavailable"
	AvailabilityUnsupported  = "unsupported"
)

type Transport interface {
	Call(ctx context.Context, action string, params map[string]any, onEvent func(json.RawMessage)) (json.RawMessage, error)
}

type Client struct {
	transport Transport
	model     string
}

func NewClient(transport Transport, model string) *Client {
	model = strings.TrimSpace(model)
	if model == "" {
		model = DefaultModel
	}
	return &Client{transport: transport, model: model}
}

type PromptMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type promptResult struct {
	Text       string `json:"text"`
	InputUsage int    `json:"input_usage,omitempty"`
	InputQuota int    `json:"input_quota,omitempty"`
}

type streamEvent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

func (c *Client) Chat(ctx context.Context, request *llm.ChatRequest) (*llm.ChatResponse, error) {
	return c.ChatStream(ctx, request, nil)
}

func (c *Client) ChatStream(ctx context.Context, request *llm.ChatRequest, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
	if request == nil {
		return nil, fmt.Errorf("chat request is required")
	}
	var messages []PromptMessage
	if len(request.Tools) > 0 {
		messages = buildToolPromptMessages(request)
	} else {
		messages = BuildPromptMessages(request)
	}
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		return nil, fmt.Errorf("Gemini Nano prompt must end with a user message")
	}
	params := map[string]any{
		"messages": messages,
		"stream":   onEvent != nil,
	}
	if request.Temperature > 0 {
		params["temperature"] = request.Temperature
	}
	if len(request.JSONSchema) > 0 {
		params["response_constraint"] = request.JSONSchema
	}

	var forward func(json.RawMessage)
	var streamErr error
	if onEvent != nil {
		push := func(delta string) error {
			return onEvent(llm.StreamEvent{Type: llm.StreamEventContentDelta, ContentDelta: delta})
		}
		if len(request.Tools) > 0 {
			push = (&toolStream{schemas: toolSchemas(request.Tools), emit: onEvent}).push
		}
		forward = func(raw json.RawMessage) {
			var event streamEvent
			if streamErr != nil || json.Unmarshal(raw, &event) != nil || event.Type != "delta" || event.Text == "" {
				return
			}
			streamErr = push(event.Text)
		}
	}
	raw, err := c.transport.Call(ctx, ActionPrompt, params, forward)
	if err != nil {
		return nil, fmt.Errorf("chrome built-in AI: %w", err)
	}
	if streamErr != nil {
		return nil, streamErr
	}
	var result promptResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("chrome built-in AI: invalid result: %w", err)
	}
	content, calls := result.Text, []llm.ToolCall(nil)
	stopReason := "end_turn"
	if len(request.Tools) > 0 {
		content, calls = ParseToolReply(result.Text, request.Tools)
		if len(calls) > 0 {
			stopReason = "tool_use"
		}
	}
	return &llm.ChatResponse{
		Model:      c.model,
		Content:    content,
		ToolCalls:  calls,
		StopReason: stopReason,
		Usage: llm.TokenUsage{
			InputTokens:  result.InputUsage,
			OutputTokens: approxTokens(result.Text),
		},
	}, nil
}

func BuildPromptMessages(request *llm.ChatRequest) []PromptMessage {
	var system []string
	if text := strings.TrimSpace(request.SystemPrompt); text != "" {
		system = append(system, text)
	}
	var out []PromptMessage
	for _, msg := range request.Messages {
		role, content := promptRoleAndContent(msg)
		if content == "" {
			continue
		}
		if role == "system" {
			system = append(system, content)
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content += "\n\n" + content
			continue
		}
		out = append(out, PromptMessage{Role: role, Content: content})
	}
	if len(system) > 0 {
		out = append([]PromptMessage{{Role: "system", Content: strings.Join(system, "\n\n")}}, out...)
	}
	return out
}

func buildToolPromptMessages(request *llm.ChatRequest) []PromptMessage {
	system := []string{toolInstructions(request.Tools)}
	if text := strings.TrimSpace(request.SystemPrompt); text != "" {
		system = append([]string{text}, system...)
	}
	var out []PromptMessage
	for _, msg := range request.Messages {
		role, content := renderToolHistory(msg)
		if role == "" {
			role, content = promptRoleAndContent(msg)
		}
		if content == "" {
			continue
		}
		if role == "system" {
			system = append(system, content)
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content += "\n\n" + content
			continue
		}
		out = append(out, PromptMessage{Role: role, Content: content})
	}
	out = append([]PromptMessage{{Role: "system", Content: strings.Join(system, "\n\n")}}, out...)
	return fitToBudget(out, ContextWindow-outputReserveTokens)
}

func promptRoleAndContent(msg llm.Message) (string, string) {
	content := strings.TrimSpace(msg.Content)
	switch msg.Role {
	case "system":
		return "system", content
	case "assistant":
		return "assistant", content
	case "tool":
		parts := make([]string, 0, len(msg.ToolResults)+1)
		if content != "" {
			parts = append(parts, content)
		}
		for _, result := range msg.ToolResults {
			if text := strings.TrimSpace(result.Content); text != "" {
				parts = append(parts, text)
			}
		}
		return "user", strings.Join(parts, "\n\n")
	default:
		return "user", content
	}
}

func approxTokens(text string) int {
	if text == "" {
		return 0
	}
	return (len(text) + 3) / 4
}

var _ llm.Client = (*Client)(nil)
var _ llm.StreamingClient = (*Client)(nil)
