package tools

import "testing"

func TestManagerPromptHintComesFromTheTool(t *testing.T) {
	manager := NewManager(t.TempDir())

	for _, name := range []string{"man", "wait_until"} {
		if manager.PromptHint(name) == "" {
			t.Fatalf("expected %s to carry its own prompt hint", name)
		}
	}
	if hint := manager.PromptHint("read"); hint != "" {
		t.Fatalf("tool without PromptHint must add nothing, got %q", hint)
	}
	manager.Unregister("man")
	if hint := manager.PromptHint("man"); hint != "" {
		t.Fatalf("hint must disappear with its tool, got %q", hint)
	}
	var missing *Manager
	if hint := missing.PromptHint("man"); hint != "" {
		t.Fatalf("nil manager must add nothing, got %q", hint)
	}
}
