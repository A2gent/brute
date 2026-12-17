package claudecli

import (
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestBuildPromptKeepsLeadingSlashAwayFromCLICommands(t *testing.T) {
	build := func(content string) string {
		return buildPrompt(&llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: content}}})
	}
	if got := build("hello"); got != "hello" {
		t.Fatalf("plain message = %q", got)
	}
	if got := build("/code-review main"); strings.HasPrefix(got, "/") || !strings.Contains(got, "User:\n/code-review main") {
		t.Fatalf("slash message = %q", got)
	}
}
