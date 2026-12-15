// subagent_prompt.go keeps sub-agent prompt composition separate from generic server handlers.
package http

import (
	"fmt"
	"sort"
	"strings"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const (
	legacyConfiguredAgentsPromptHeader      = "Available Docker-backed configured agents for delegation:"
	legacySavedConfiguredAgentsPromptHeader = "Available Docker-backed configured agents for delegation (saved locally):"
	runningConfiguredAgentsPromptHeader     = "Currently running Docker-backed configured agents for delegation:"
	legacyRunningAgentsPromptHeader         = "Running agents for delegate_to_agent:"
	availableConfiguredAgentsPromptHeader   = "Configured agents for delegate_to_agent (started on demand):"
)

func (s *Server) resolveSubAgentsSection(sess *session.Session) (string, int) {
	entries, err := s.enabledDelegationAgents(sessionProjectIDForPrompt(sess))
	if err != nil {
		logging.Warn("Failed to list configured agents for system prompt: %v", err)
		return "", 0
	}
	if len(entries) == 0 {
		return "", 0
	}

	sort.SliceStable(entries, func(i, j int) bool {
		leftName := strings.ToLower(strings.TrimSpace(entries[i].Name))
		rightName := strings.ToLower(strings.TrimSpace(entries[j].Name))
		if leftName == rightName {
			return strings.ToLower(strings.TrimSpace(entries[i].ID)) < strings.ToLower(strings.TrimSpace(entries[j].ID))
		}
		return leftName < rightName
	})
	lines := make([]string, 0, len(entries)+1)
	lines = append(lines, availableConfiguredAgentsPromptHeader)
	for _, entry := range entries {
		line := fmt.Sprintf("- %s - %s", entry.ID, entry.Name)
		if metrics := strings.TrimSpace(entry.Metrics.CompactString()); metrics != "" {
			line += fmt.Sprintf(" (%s)", metrics)
		}
		lines = append(lines, line)
	}

	section := strings.Join(lines, "\n")
	return section, estimateTokensApprox(section)
}

func sessionProjectIDForPrompt(sess *session.Session) string {
	if sess == nil || sess.ProjectID == nil {
		return ""
	}
	return strings.TrimSpace(*sess.ProjectID)
}

// composeSubAgentSystemPromptSnapshot builds a system prompt snapshot for a
// sub-agent using its own instruction blocks configuration. It runs the same
// section registry as the main agent but uses a sub-agent-specific base prompt
// and omits main-agent-only sections such as the sub-agents listing (to
// prevent recursion).
func (s *Server) composeSubAgentSystemPromptSnapshot(sa *storage.SubAgent, sess *session.Session) *systemPromptSnapshot {
	return s.composeSubAgentSystemPromptSnapshotForTools(sa, sess, s.sessionPromptToolSet(sess))
}

func (s *Server) composeSubAgentSystemPromptSnapshotForTools(sa *storage.SubAgent, sess *session.Session, toolSet *promptToolSet) *systemPromptSnapshot {
	settings, _ := s.store.GetSettings()
	c, basePrompt := s.newPromptCtx(sess, settings, sa, toolSet)
	return c.compose(basePrompt)
}
