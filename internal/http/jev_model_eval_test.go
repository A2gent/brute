package http

import (
	"context"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/jev"
	"github.com/A2gent/brute/internal/llm/jev/jeveval"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func jevEvalPromptCases(t *testing.T, name, question string, call func(*Server, string)) []jeveval.Case {
	t.Helper()
	t.Setenv("TYPESAFE_API_KEY", "")
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var prompts []struct {
		ID, Prompt string
		Expect     []string
	}
	jeveval.Load(t, name+".json", &prompts)
	var cases []jeveval.Case
	for _, p := range prompts {
		body := jeveval.Capture(t, func(_ *jev.Client, baseURL string) {
			cfg := config.DefaultConfig()
			cfg.WorkDir = t.TempDir()
			cfg.Tools.JevEffort.Enabled = true
			cfg.Providers["jev"] = config.Provider{APIKey: "capture-only", BaseURL: baseURL}
			call(&Server{config: cfg, store: store}, p.Prompt)
		})
		cases = append(cases, jeveval.Case{ID: p.ID, Body: body, Expect: map[string][]string{question: p.Expect}})
	}
	return cases
}

func TestJevModelEvalRunMode(t *testing.T) {
	jeveval.Run(t, "run_mode", jevEvalPromptCases(t, "run_mode", "run_mode", func(s *Server, prompt string) {
		s.classifySessionRunMode(context.Background(), prompt, session.New("eval"))
	}))
}

func TestJevModelEvalEffort(t *testing.T) {
	jeveval.Run(t, "effort", jevEvalPromptCases(t, "effort", "effort", func(s *Server, prompt string) {
		target := &executionTarget{ProviderType: config.ProviderOpenAI, Model: "gpt-5.4"}
		s.applyJevEffort(context.Background(), target, prompt, session.New("eval"))
	}))
}
