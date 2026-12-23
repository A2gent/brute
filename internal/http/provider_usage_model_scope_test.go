package http

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/antigravitycli"
	"github.com/A2gent/brute/internal/llm/fallback"
)

func useAntigravityTestUsage(t *testing.T, server *Server, summary antigravitycli.QuotaSummary) {
	t.Helper()
	agyPath := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(agyPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AAGENT_ANTIGRAVITY_CLI_PATH", agyPath)
	server.config.Providers[string(config.ProviderGoogle)] = config.Provider{
		Name:     string(config.ProviderGoogle),
		AuthMode: config.GoogleAuthModeAntigravity,
		Model:    "gemini-4-neon-medium",
	}

	antigravityUsage.mu.Lock()
	previousFetch := antigravityUsage.fetch
	antigravityUsage.fetch = func(context.Context) (antigravitycli.QuotaSummary, error) { return summary, nil }
	antigravityUsage.valid = false
	antigravityUsage.mu.Unlock()
	t.Cleanup(func() {
		antigravityUsage.mu.Lock()
		antigravityUsage.fetch = previousFetch
		antigravityUsage.valid = false
		antigravityUsage.mu.Unlock()
	})
}

func TestAntigravityExhaustedClaudeBucketDoesNotSkipGeminiNode(t *testing.T) {
	server, cfg := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	resetAt := time.Now().Add(6 * 24 * time.Hour).UTC().Format(time.RFC3339)
	useAntigravityTestUsage(t, server, antigravitycli.QuotaSummary{Groups: []antigravitycli.QuotaGroup{
		{DisplayName: "Claude and GPT models", Buckets: []antigravitycli.QuotaBucket{{Window: "weekly", RemainingFraction: 0, ResetTime: resetAt}}},
		{DisplayName: "Gemini Models", Buckets: []antigravitycli.QuotaBucket{{Window: "weekly", RemainingFraction: 0.8, ResetTime: resetAt}}},
	}})
	cfg.Providers[string(config.ProviderFallback)] = config.Provider{FallbackChainNodes: []config.FallbackChainNode{
		{Provider: string(config.ProviderGoogle), Model: "claude-opus-5-5-medium"},
		{Provider: string(config.ProviderGoogle), Model: "gemini-4-neon-medium"},
		{Provider: string(config.ProviderOpenAI), Model: "gpt-5.5"},
	}}
	claudeNode := fallback.Node{Name: string(config.ProviderGoogle), Model: "claude-opus-5-5-medium"}
	geminiNode := fallback.Node{Name: string(config.ProviderGoogle), Model: "gemini-4-neon-medium"}

	t.Run("chain skipper", func(t *testing.T) {
		if skip, _, _ := server.fallbackNodeUsageSkip(context.Background(), claudeNode); !skip {
			t.Fatal("claude node must be skipped while the Claude and GPT weekly bucket is exhausted")
		}
		if skip, reason, _ := server.fallbackNodeUsageSkip(context.Background(), geminiNode); skip {
			t.Fatalf("gemini node skipped by another family's bucket: %s", reason)
		}
	})

	t.Run("shared probe", func(t *testing.T) {
		probe := server.newUsageProbe()
		if verdict := probe.verdict(context.Background(), claudeNode.Name, claudeNode.Model); !verdict.skip {
			t.Fatalf("claude verdict = %+v, want skip", verdict)
		}
		if verdict := probe.verdict(context.Background(), geminiNode.Name, geminiNode.Model); verdict.skip || !verdict.known {
			t.Fatalf("gemini verdict = %+v, want known and usable", verdict)
		}
	})

	t.Run("preflight", func(t *testing.T) {
		sess := sessionForPreflight(t, server)
		server.preflightFallbackStart(context.Background(), config.ProviderFallback, sess)
		if got := sessionFallbackStartIndex(sess, config.ProviderFallback); got != 1 {
			t.Fatalf("fallback start = %d, want 1 (the gemini node)", got)
		}
	})

	t.Run("router", func(t *testing.T) {
		claudeRule := config.RouterRule{Match: "coding", Provider: string(config.ProviderGoogle), Model: claudeNode.Model}
		geminiRule := config.RouterRule{Match: "chat", Provider: string(config.ProviderGoogle), Model: geminiNode.Model}
		if verdict := server.routingRuleUsageVerdict(context.Background(), server.newUsageProbe(), claudeRule, nil); !verdict.skip {
			t.Fatal("router must skip the claude rule")
		}
		if verdict := server.routingRuleUsageVerdict(context.Background(), server.newUsageProbe(), geminiRule, nil); verdict.skip {
			t.Fatalf("router skipped the gemini rule: %s", verdict.reason)
		}
	})
}

func TestUsageBarsForModelKeepsUnscopedAndUnknownModels(t *testing.T) {
	bars := []ProviderUsageBar{
		{Label: "Claude and GPT weekly", ModelScope: []string{"claude", "gpt"}},
		{Label: "Gemini weekly", ModelScope: []string{"gemini"}},
		{Label: "Account weekly"},
	}
	cases := map[string][]string{
		"gemini-4-neon-medium": {"Gemini weekly", "Account weekly"},
		"GPT-OSS-120B":         {"Claude and GPT weekly", "Account weekly"},
		"":                     {"Claude and GPT weekly", "Gemini weekly", "Account weekly"},
		"mystery-model":        {"Claude and GPT weekly", "Gemini weekly", "Account weekly"},
	}
	for model, want := range cases {
		got := usageBarsForModel(bars, model)
		labels := make([]string, 0, len(got))
		for _, bar := range got {
			labels = append(labels, bar.Label)
		}
		if len(labels) != len(want) {
			t.Fatalf("model %q bars = %v, want %v", model, labels, want)
		}
		for i := range want {
			if labels[i] != want[i] {
				t.Fatalf("model %q bars = %v, want %v", model, labels, want)
			}
		}
	}
}

func TestAntigravityUsageBarsCarryModelScope(t *testing.T) {
	bars := antigravityUsageBars(antigravitycli.QuotaSummary{Groups: []antigravitycli.QuotaGroup{
		{DisplayName: "Claude and GPT models", Buckets: []antigravitycli.QuotaBucket{{Window: "weekly", RemainingFraction: 1}}},
		{DisplayName: "Gemini Models", Buckets: []antigravitycli.QuotaBucket{{Window: "5h", RemainingFraction: 1}}},
	}})
	if len(bars) != 2 {
		t.Fatalf("bars = %+v", bars)
	}
	if got := bars[0].ModelScope; len(got) != 2 || got[0] != "claude" || got[1] != "gpt" {
		t.Fatalf("claude bar scope = %v", got)
	}
	if got := bars[1].ModelScope; len(got) != 1 || got[0] != "gemini" {
		t.Fatalf("gemini bar scope = %v", got)
	}
}
