package gemini

import "strings"

// Only thinking models accept reasoning_effort on the OpenAI-compatible API:
// https://ai.google.dev/gemini-api/docs/openai#thinking
func requestReasoningEffort(model, effort string) string {
	effort = strings.ToLower(strings.TrimSpace(effort))
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	if effort == "" || !(strings.HasPrefix(m, "gemini-2.5") || strings.HasPrefix(m, "gemini-3")) {
		return ""
	}
	return effort
}
