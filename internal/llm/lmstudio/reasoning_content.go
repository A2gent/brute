package lmstudio

import (
	"encoding/json"

	"github.com/A2gent/brute/internal/llm"
)

// DeepSeek rejects requests with tools (400) unless earlier assistant turns
// carry their reasoning_content. The parent proxy relays it for child agents.
// https://api-docs.deepseek.com/guides/thinking_mode#tool-calls
func (c *Client) keepsReasoningContent() bool {
	return c.providerName() == "DeepSeek" || c.RelayReasoning
}

func (c *Client) reasoningItems(text string) []json.RawMessage {
	if !c.keepsReasoningContent() {
		return nil
	}
	return llm.ReasoningContentItems(text)
}

// replayedReasoning returns an empty string, not nil, for DeepSeek turns without
// stored reasoning (other provider, compaction) because the field is mandatory.
func (c *Client) replayedReasoning(msg llm.Message) *string {
	if msg.Role != "assistant" || !c.keepsReasoningContent() {
		return nil
	}
	text := llm.ReasoningContent(msg.ReasoningItems)
	if text == "" && c.providerName() != "DeepSeek" {
		return nil
	}
	return &text
}
