package tools

import "strings"

type PromptHinter interface {
	PromptHint() string
}

func (m *Manager) PromptHint(name string) string {
	if m == nil {
		return ""
	}
	tool, ok := m.Get(name)
	if !ok {
		return ""
	}
	hinter, ok := tool.(PromptHinter)
	if !ok {
		return ""
	}
	return strings.TrimSpace(hinter.PromptHint())
}
