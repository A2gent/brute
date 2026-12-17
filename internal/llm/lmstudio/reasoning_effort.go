package lmstudio

import (
	"strings"
)

func (c *Client) requestReasoningEffort(model, effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" {
		return ""
	}
	if strings.TrimSpace(c.ErrorLabel) != "" {
		return effort
	}
	if SupportsReasoningEffort(c.baseURL, model) {
		return effort
	}
	return ""
}

// SupportsReasoningEffort reports whether the OpenAI-compatible upstream at
// baseURL accepts reasoning_effort for model. Unsupported models reject the
// parameter, so it is sent only to known reasoning models:
// https://docs.x.ai/developers/model-capabilities/text/reasoning
// https://ai.google.dev/gemini-api/docs/openai#thinking
// https://api-docs.deepseek.com/guides/thinking_mode
func SupportsReasoningEffort(baseURL, model string) bool {
	base := strings.ToLower(strings.TrimSpace(baseURL))
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	switch {
	case strings.Contains(base, "api.x.ai"):
		return isGrokReasoningModel(m)
	case strings.Contains(base, "api.subq.ai"):
		return strings.HasPrefix(m, "subq-savant")
	case strings.Contains(base, "api.deepseek.com"):
		return true
	case strings.Contains(base, "generativelanguage.googleapis.com"):
		return strings.HasPrefix(m, "gemini-2.5") || strings.HasPrefix(m, "gemini-3")
	case strings.Contains(base, "openrouter.ai"):
		return true
	}
	return false
}

func isGrokReasoningModel(model string) bool {
	if strings.HasPrefix(model, "grok-3-mini") || strings.HasPrefix(model, "grok-4.20-multi-agent") {
		return true
	}
	for _, version := range []string{"grok-4.5", "grok-4.6", "grok-4.7", "grok-4.8", "grok-4.9"} {
		if model == version || strings.HasPrefix(model, version+"-") {
			return true
		}
	}
	return false
}
