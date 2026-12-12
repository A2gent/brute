package claudecli

import "strings"

// Claude Code accepts --effort low|medium|high|xhigh|max and silently downgrades
// levels the selected model does not support.
func cliEffort(effort string) string {
	switch effort = strings.ToLower(strings.TrimSpace(effort)); effort {
	case "low", "medium", "high", "xhigh", "max":
		return effort
	default:
		return ""
	}
}
