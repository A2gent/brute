package tools

import "strings"

type ManualProvider interface {
	Manual() string
}

func ToolManual(tool Tool) string {
	provider, ok := tool.(ManualProvider)
	if !ok {
		return ""
	}
	return strings.TrimSpace(provider.Manual())
}

func (m *Manager) Manual(name string) string {
	if m == nil {
		return ""
	}
	tool, ok := m.Get(name)
	if !ok {
		return ""
	}
	return ToolManual(tool)
}
