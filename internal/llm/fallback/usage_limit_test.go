package fallback

import (
	"context"
	"errors"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestIsUsageLimitError(t *testing.T) {
	for reason, want := range map[string]bool{
		"You've hit your session limit":          true,
		"Claude AI usage limit reached":          true,
		"insufficient_quota":                     true,
		"upstream returned (429) Too Many":       true,
		"read tcp: connection reset by peer":     false,
		"model_not_found":                        false,
		"maximum context length limit exceeded":  false,
		"permission denied for tool":             false,
		"Request failed: authentication failed":  false,
		"anthropic: internal server error (500)": false,
	} {
		if got := IsUsageLimitError(reason); got != want {
			t.Errorf("IsUsageLimitError(%q) = %v, want %v", reason, got, want)
		}
	}
}

// Errors wrapped as unsafe for retry (every Claude CLI failure) still stop the
// chain; only a plain provider error with a plan-limit message moves it on.
func TestPlanLimitMessageFallsBackToNextProvider(t *testing.T) {
	planLimit := errors.New("You've hit your session limit")
	if !isFallbackableError(context.Background(), planLimit) {
		t.Fatal("an exhausted plan must let the chain try the next provider")
	}
	if isFallbackableError(context.Background(), llm.UnsafeForRetry(planLimit)) {
		t.Fatal("an error marked unsafe for retry must not be replayed on another provider")
	}
}
