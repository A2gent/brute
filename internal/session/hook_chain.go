package session

import "strings"

// HookChainKey stores the comma-separated job IDs whose runs led to this session. It
// travels to every session started from it, so event hooks cannot re-trigger themselves.
const HookChainKey = "hook_chain"

// HookRootKey stores the turn that started the chain; each hook runs once per root.
const HookRootKey = "hook_root"

// HookChain returns the inherited chain plus the job that started this session.
func (s *Session) HookChain() []string {
	var chain []string
	if stored, _ := s.Metadata[HookChainKey].(string); stored != "" {
		chain = strings.Split(stored, ",")
	}
	if s.JobID != nil && *s.JobID != "" {
		chain = append(chain, *s.JobID)
	}
	return chain
}

// HasFollowUpMessage reports whether the user sent another message after the first one.
// Compaction and provider transitions add generated prompts and copies, which do not count.
func (s *Session) HasFollowUpMessage() bool {
	first := s.InitialUserMessage()
	if first == nil {
		return false
	}
	for _, msg := range s.Messages {
		if isInitialUserMessage(msg) && msg.Content != first.Content {
			return true
		}
	}
	return false
}

// SetHookChain records the lineage inherited from the session or event that started this one.
func (s *Session) SetHookChain(chain []string) {
	if len(chain) == 0 {
		return
	}
	if s.Metadata == nil {
		s.Metadata = make(map[string]interface{})
	}
	s.Metadata[HookChainKey] = strings.Join(chain, ",")
}
