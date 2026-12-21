package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestSuggestSessionTool_Execute(t *testing.T) {
	tool := NewSuggestSessionTool()

	t.Run("formats valid action card fence", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]interface{}{
			"title":    "Fix cache invalidation",
			"label":    "Create fix session",
			"severity": "HIGH",
			"files":    []string{" src/cache.ts ", "src/cache.ts", "src/api.ts"},
			"prompt":   "Implement the cache invalidation fix and verify with tests.",
		})

		result, err := tool.Execute(context.Background(), raw)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if !result.Success {
			t.Fatalf("expected success, got error: %s", result.Error)
		}
		if !strings.HasPrefix(result.Output, "```a2gent-session\n") || !strings.HasSuffix(result.Output, "\n```") {
			t.Fatalf("expected a2gent-session fenced block, got %q", result.Output)
		}
		if !strings.Contains(result.Output, `"severity": "high"`) {
			t.Fatalf("expected normalized severity, got %q", result.Output)
		}
		if strings.Count(result.Output, "src/cache.ts") != 1 {
			t.Fatalf("expected duplicate files to be removed, got %q", result.Output)
		}

		metadataCard, ok := result.Metadata["card"].(SuggestSessionParams)
		if !ok {
			t.Fatalf("expected card metadata, got %#v", result.Metadata["card"])
		}
		if metadataCard.Title != "Fix cache invalidation" || metadataCard.Label != "Create fix session" {
			t.Fatalf("unexpected card metadata: %#v", metadataCard)
		}
	})

	t.Run("keeps trimmed agent_id", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]interface{}{
			"title":    "Review migration",
			"prompt":   "Review the migration.",
			"agent_id": " reviewer ",
		})
		result, err := tool.Execute(context.Background(), raw)
		if err != nil || !result.Success {
			t.Fatalf("unexpected failure: %v %#v", err, result)
		}
		if !strings.Contains(result.Output, `"agent_id": "reviewer"`) {
			t.Fatalf("expected agent_id in card, got %q", result.Output)
		}
	})

	t.Run("requires title and prompt", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]interface{}{
			"title":  " ",
			"prompt": "Implement something",
		})

		result, err := tool.Execute(context.Background(), raw)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if result.Success || !strings.Contains(result.Error, "title is required") {
			t.Fatalf("expected title validation failure, got %#v", result)
		}
	})

	t.Run("validates severity", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]interface{}{
			"title":    "Follow up",
			"prompt":   "Investigate follow-up.",
			"severity": "critical",
		})

		result, err := tool.Execute(context.Background(), raw)
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}
		if result.Success || !strings.Contains(result.Error, "severity must be") {
			t.Fatalf("expected severity validation failure, got %#v", result)
		}
	})
}

type stubOpenSuggestionLimiter struct {
	openCount int
	limit     int
	allowed   bool
	calls     int
}

func (s *stubOpenSuggestionLimiter) CheckAndTrackSuggestion(_ context.Context, _ SuggestSessionParams, _ string) (int, int, bool) {
	s.calls++
	return s.openCount, s.limit, s.allowed
}

func TestSuggestSessionTool_LimitGuidance(t *testing.T) {
	limiter := &stubOpenSuggestionLimiter{openCount: 5, limit: 5, allowed: false}
	tool := NewSuggestSessionToolWithLimiter(limiter)

	raw, _ := json.Marshal(map[string]interface{}{
		"title":  "Sixth finding",
		"prompt": "Fix the sixth finding.",
	})
	result, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if result.Success {
		t.Fatalf("expected limit rejection, got success: %#v", result)
	}
	if !strings.Contains(result.Error, "5/5") || !strings.Contains(result.Error, "Combine") || !strings.Contains(result.Error, "prioritize") {
		t.Fatalf("expected combine/prioritize guidance, got %q", result.Error)
	}

	completedRaw, _ := json.Marshal(map[string]interface{}{
		"title":     "Already done",
		"prompt":    "Already handled.",
		"completed": true,
	})
	completedRes, err := tool.Execute(context.Background(), completedRaw)
	if err != nil || !completedRes.Success {
		t.Fatalf("completed card should bypass open limit, got err=%v res=%#v", err, completedRes)
	}
	if limiter.calls != 1 {
		t.Fatalf("limiter calls = %d, want 1", limiter.calls)
	}
}

func TestSessionActionCardKey_Deterministic(t *testing.T) {
	keyA := SessionActionCardKey(SuggestSessionParams{
		Title:    "Fix cache",
		Severity: "HIGH",
		Files:    []string{"b.go", "a.go", "a.go"},
		Prompt:   "Fix it.",
	})
	keyB := SessionActionCardKey(SuggestSessionParams{
		Title:    " Fix cache ",
		Severity: "high",
		Files:    []string{"a.go", "b.go"},
		Prompt:   "Fix it.",
	})
	if !strings.HasPrefix(keyA, "sac_") || keyA != keyB {
		t.Fatalf("expected stable matching card keys, got %q vs %q", keyA, keyB)
	}
}
