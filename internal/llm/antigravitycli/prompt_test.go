package antigravitycli

import (
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestBuildPromptDropsSuggestToolGuidance(t *testing.T) {
	system := "Be concise.\nAvailable built-in tools:\n- bash\n- suggest_session\n- suggest_git_commit\n- When done, call suggest_git_commit exactly once.\nKeep reading files before editing."

	prompt := buildPrompt(&llm.ChatRequest{
		SystemPrompt: system,
		Messages:     []llm.Message{{Role: "user", Content: "fix it"}},
	})

	if strings.Contains(prompt, "- suggest_session\n") || strings.Contains(prompt, "call suggest_git_commit exactly once") {
		t.Fatalf("suggest tool guidance leaked into prompt:\n%s", prompt)
	}
	for _, kept := range []string{"Be concise.", "- bash", "Keep reading files before editing."} {
		if !strings.Contains(prompt, kept) {
			t.Fatalf("prompt lost %q:\n%s", kept, prompt)
		}
	}
}

func TestBuildPromptPrefixForbidsSuggestTools(t *testing.T) {
	prompt := buildPrompt(&llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if !strings.Contains(prompt, "never call them") {
		t.Fatalf("prefix does not forbid suggest tools:\n%s", prompt)
	}
}
