package llm

import "encoding/json"

const reasoningContentItemType = "reasoning_content"

type reasoningContentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ReasoningContentItems wraps plain-text reasoning as ReasoningItems, so it is
// persisted with the assistant turn and can be replayed to providers such as
// DeepSeek. The type keeps it apart from OpenAI's encrypted reasoning items.
func ReasoningContentItems(text string) []json.RawMessage {
	if text == "" {
		return nil
	}
	raw, err := json.Marshal(reasoningContentItem{Type: reasoningContentItemType, Text: text})
	if err != nil {
		return nil
	}
	return []json.RawMessage{raw}
}

func ReasoningContent(items []json.RawMessage) string {
	text := ""
	for _, raw := range items {
		var item reasoningContentItem
		if json.Unmarshal(raw, &item) == nil && item.Type == reasoningContentItemType {
			text += item.Text
		}
	}
	return text
}
