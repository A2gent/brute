package http

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
	"github.com/A2gent/brute/internal/tools/integrationtools"
)

const runModeInstructionBlockType = "run_mode"

type promptToolSet struct {
	names        []string
	index        map[string]struct{}
	readOnly     bool
	schemaTokens int
}

func newPromptToolSet(defs []llm.ToolDefinition, readOnly bool) *promptToolSet {
	set := &promptToolSet{index: make(map[string]struct{}, len(defs)), readOnly: readOnly}
	for _, def := range defs {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}
		if _, seen := set.index[name]; seen {
			continue
		}
		set.index[name] = struct{}{}
		set.names = append(set.names, name)
		if raw, err := json.Marshal(def); err == nil {
			set.schemaTokens += estimateTokensApprox(string(raw))
		}
	}
	sort.Slice(set.names, func(i, j int) bool {
		return strings.ToLower(set.names[i]) < strings.ToLower(set.names[j])
	})
	return set
}

func (t *promptToolSet) has(name string) bool {
	if t == nil {
		return true
	}
	_, ok := t.index[name]
	return ok
}

func (t *promptToolSet) hasAny(names ...string) bool {
	for _, name := range names {
		if t.has(name) {
			return true
		}
	}
	return false
}

func (t *promptToolSet) isReadOnly() bool {
	return t != nil && t.readOnly
}

func (t *promptToolSet) integrationProviderVisible(provider string) bool {
	return t == nil || t.hasAny(integrationtools.ProviderToolNames(provider)...)
}

func (t *promptToolSet) stamp(snapshot *systemPromptSnapshot) {
	if t == nil || snapshot == nil {
		return
	}
	snapshot.ToolNames = append([]string{}, t.names...)
	snapshot.ToolsEstimated = t.schemaTokens
	snapshot.ReadOnly = t.readOnly
}

func (t *promptToolSet) restrictedTo(names []string) *promptToolSet {
	if t == nil {
		return nil
	}
	restricted := &promptToolSet{index: make(map[string]struct{}, len(names)), readOnly: t.readOnly}
	keep := make(map[string]struct{}, len(names))
	for _, name := range names {
		keep[name] = struct{}{}
	}
	for _, name := range t.names {
		if _, ok := keep[name]; ok {
			restricted.index[name] = struct{}{}
			restricted.names = append(restricted.names, name)
		}
	}
	return restricted
}

// A frozen prompt can absorb newly enabled tools by appending to it. Removed
// tools or a run-mode change leave stale text behind, so those rebuild instead.
// enable_tools itself drops out once nothing is left to enable.
func (t *promptToolSet) expansionOf(snapshot *systemPromptSnapshot) ([]string, bool) {
	if t == nil || snapshot == nil || !snapshot.Frozen || snapshot.ReadOnly != t.readOnly {
		return nil, false
	}
	frozen := make(map[string]struct{}, len(snapshot.ToolNames))
	for _, name := range snapshot.ToolNames {
		if !t.has(name) && name != tools.EnableToolsToolName {
			return nil, false
		}
		frozen[name] = struct{}{}
	}
	added := make([]string, 0)
	for _, name := range t.names {
		if _, ok := frozen[name]; !ok {
			added = append(added, name)
		}
	}
	return added, len(added) > 0
}

func (snapshot *systemPromptSnapshot) matchesTools(t *promptToolSet) bool {
	if t == nil {
		return true
	}
	if snapshot == nil || snapshot.ToolNames == nil {
		return false
	}
	return snapshot.ReadOnly == t.readOnly && slices.Equal(snapshot.ToolNames, t.names)
}

func (s *Server) sessionPromptToolSet(sess *session.Session) *promptToolSet {
	if sess == nil || s.toolManager == nil {
		return nil
	}
	defs := agent.SessionToolDefinitions(s.toolManagerForSession(sess).GetDefinitions(), sess, s.readOnlyExtraTools(sess))
	return newPromptToolSet(defs, sess.IsAutoReadOnly())
}

func (s *Server) readOnlyExtraTools(sess *session.Session) []string {
	if s == nil || s.store == nil || sess == nil || !sess.IsAutoReadOnly() {
		return nil
	}
	subAgentID, _ := sess.Metadata["sub_agent_id"].(string)
	if strings.TrimSpace(subAgentID) == "" {
		return nil
	}
	subAgent, err := s.store.GetSubAgent(subAgentID)
	if err != nil || subAgent == nil {
		return nil
	}
	return subAgent.EnabledTools
}

func (s *Server) systemPromptForTools(sess *session.Session, defs []llm.ToolDefinition) string {
	if sess == nil {
		return ""
	}
	toolSet := newPromptToolSet(defs, sess.IsAutoReadOnly())
	if snapshot := sessionSystemPromptSnapshot(sess); snapshot != nil && snapshot.Frozen && snapshot.matchesTools(toolSet) {
		return snapshot.CombinedPrompt
	}
	snapshot, err := s.freezeSystemPromptSnapshot(sess, toolSet)
	if err != nil {
		logging.Warn("Failed to freeze system prompt for session %s tool set: %v", sess.ID, err)
		return ""
	}
	if snapshot == nil {
		return ""
	}
	return strings.TrimSpace(snapshot.CombinedPrompt)
}

func (s *Server) withSessionPromptTools(cfg agent.Config) agent.Config {
	cfg.SystemPromptForTools = s.systemPromptForTools
	return cfg
}

func readOnlyRunPromptSection(toolSet *promptToolSet) (string, systemPromptBlockSnapshot, bool) {
	if !toolSet.isReadOnly() {
		return "", systemPromptBlockSnapshot{}, false
	}
	section := agent.ReadOnlyRunPromptNotice
	return section, systemPromptBlockSnapshot{
		Type:            runModeInstructionBlockType,
		Enabled:         true,
		ResolvedContent: section,
		EstimatedTokens: estimateTokensApprox(section),
	}, true
}
