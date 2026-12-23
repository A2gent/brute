package fallback

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
)

type countingLLM struct {
	calls       int
	err         error
	lastRequest *llm.ChatRequest
}

func (c *countingLLM) Chat(ctx context.Context, request *llm.ChatRequest) (*llm.ChatResponse, error) {
	c.calls++
	c.lastRequest = request
	return nil, c.err
}

func TestIsRetryableError_ContextCanceledWithActiveContext(t *testing.T) {
	ctx := context.Background()
	err := errors.New("request failed: Post \"https://example.com\": context canceled")

	if !isRetryableError(ctx, err) {
		t.Fatalf("expected provider-side context canceled error to be retryable")
	}
}

func TestIsRetryableError_ContextCanceledWithCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := errors.New("request failed: Post \"https://example.com\": context canceled")

	if isRetryableError(ctx, err) {
		t.Fatalf("expected canceled context to be non-retryable")
	}
}

func TestIsFallbackableError_ContextCanceledWithActiveContext(t *testing.T) {
	ctx := context.Background()
	err := errors.New("request failed: Post \"https://example.com\": context canceled")

	if !isFallbackableError(ctx, err) {
		t.Fatalf("expected provider-side context canceled error to be fallbackable")
	}
}

func TestIsRetryableError_UnsafeForRetryMarker(t *testing.T) {
	ctx := context.Background()
	unsafeErr := llm.UnsafeForRetry(errors.New("Claude CLI failed after process start"))
	if isRetryableError(ctx, unsafeErr) {
		t.Fatalf("expected explicitly unsafe error to be non-retryable")
	}
	if isFallbackableError(ctx, unsafeErr) {
		t.Fatalf("expected explicitly unsafe error to be non-fallbackable")
	}
}

func TestIsFallbackableError_UnsafeAuthenticationFailure(t *testing.T) {
	ctx := context.Background()
	err := llm.UnsafeForRetry(errors.New("Claude CLI failed: Failed to authenticate: OAuth session expired and could not be refreshed"))

	if !isFallbackableError(ctx, err) {
		t.Fatal("expected authentication failure to fall back even when retrying the same provider is unsafe")
	}
}

func TestClientChat_SkipsNodeWhenUsageLimitKnown(t *testing.T) {
	primary := &countingLLM{err: errors.New("primary should not run")}
	secondary := &countingLLM{}
	client := NewClient([]Node{
		{Name: "primary", Model: "model-a", Client: primary},
		{Name: "secondary", Model: "model-b", Client: secondary},
	}, WithNodeSkipper(func(ctx context.Context, node Node) (bool, string, time.Time) {
		if node.Name == "primary" {
			return true, "Claude 5h resets 2026-07-28T20:00:00Z", time.Time{}
		}
		return false, "", time.Time{}
	}))

	_, err := client.Chat(context.Background(), &llm.ChatRequest{})
	if err != nil {
		t.Fatalf("expected secondary to succeed, got %v", err)
	}
	if primary.calls != 0 {
		t.Fatalf("expected primary provider to be skipped, got %d calls", primary.calls)
	}
	if secondary.calls != 1 {
		t.Fatalf("expected secondary provider to be called once, got %d calls", secondary.calls)
	}
}

func TestClientChatAppliesNodeReasoningEffort(t *testing.T) {
	provider := &countingLLM{}
	client := NewClient([]Node{{
		Name:            "openai_codex",
		Model:           "gpt-5.6-codex",
		ReasoningEffort: "high",
		Client:          provider,
	}})

	if _, err := client.Chat(context.Background(), &llm.ChatRequest{ReasoningEffort: "low"}); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if provider.lastRequest == nil || provider.lastRequest.ReasoningEffort != "high" {
		t.Fatalf("node reasoning effort was not applied: %#v", provider.lastRequest)
	}
}

func TestClientChatPreservesRequestReasoningEffortWhenNodeUnset(t *testing.T) {
	provider := &countingLLM{}
	client := NewClient([]Node{{Name: "openai_codex", Model: "gpt-5.6-codex", Client: provider}})

	if _, err := client.Chat(context.Background(), &llm.ChatRequest{ReasoningEffort: "medium"}); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if provider.lastRequest == nil || provider.lastRequest.ReasoningEffort != "medium" {
		t.Fatalf("request reasoning effort should be preserved: %#v", provider.lastRequest)
	}
}

func TestClientChat_AllNodesSkippedReturnsAggregateError(t *testing.T) {
	primary := &countingLLM{}
	client := NewClient([]Node{
		{Name: "primary", Client: primary},
		{Name: "secondary", Client: &countingLLM{}},
	}, WithNodeSkipper(func(ctx context.Context, node Node) (bool, string, time.Time) {
		return true, "usage limit reached", time.Time{}
	}))

	_, err := client.Chat(context.Background(), &llm.ChatRequest{})
	if err == nil {
		t.Fatal("expected error when all nodes are skipped")
	}
	if primary.calls != 0 {
		t.Fatalf("expected providers to be skipped without calls, got %d", primary.calls)
	}
}

func TestClientChat_DoesNotRetryOrFallbackOnUnsafeError(t *testing.T) {
	primary := &countingLLM{err: llm.UnsafeForRetry(errors.New("native tool execution may have started"))}
	secondary := &countingLLM{err: errors.New("secondary should not run")}
	client := NewClient([]Node{
		{Name: "primary", Client: primary},
		{Name: "secondary", Client: secondary},
	}, WithMaxRetries(3))

	_, err := client.Chat(context.Background(), &llm.ChatRequest{})
	if err == nil {
		t.Fatal("expected error")
	}
	if primary.calls != 1 {
		t.Fatalf("expected primary provider to be called once, got %d", primary.calls)
	}
	if secondary.calls != 0 {
		t.Fatalf("expected secondary provider to be skipped for unsafe error, got %d calls", secondary.calls)
	}
}

func TestClientChatStream_FallsBackOnUnsafeAuthenticationFailure(t *testing.T) {
	primary := &countingLLM{err: llm.UnsafeForRetry(errors.New("Claude CLI failed: Failed to authenticate: OAuth session expired and could not be refreshed"))}
	secondary := &countingLLM{}
	client := NewClient([]Node{
		{Name: "anthropic", Client: primary},
		{Name: "openai_codex", Client: secondary},
	}, WithMaxRetries(3))

	_, err := client.ChatStream(context.Background(), &llm.ChatRequest{}, nil)
	if err != nil {
		t.Fatalf("expected secondary provider to succeed, got %v", err)
	}
	if primary.calls != 1 {
		t.Fatalf("expected unsafe auth failure not to retry primary, got %d calls", primary.calls)
	}
	if secondary.calls != 1 {
		t.Fatalf("expected fallback provider to be called once, got %d calls", secondary.calls)
	}
}
