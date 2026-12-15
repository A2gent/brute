package fallback

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

type nativeToolsThenFailLLM struct {
	calls int
}

func (c *nativeToolsThenFailLLM) Chat(ctx context.Context, request *llm.ChatRequest) (*llm.ChatResponse, error) {
	return c.ChatStream(ctx, request, nil)
}

func (c *nativeToolsThenFailLLM) ChatStream(ctx context.Context, request *llm.ChatRequest, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
	c.calls++
	if onEvent != nil {
		_ = onEvent(llm.StreamEvent{Type: llm.StreamEventToolStarted})
	}
	return nil, errors.New("exit status 1")
}

func TestClientChatStreamNativeToolsFailureEmitsProviderTrace(t *testing.T) {
	primary := &nativeToolsThenFailLLM{}
	secondary := &countingLLM{}
	client := NewClient([]Node{
		{Name: "claude_code", Model: "opus", Client: primary},
		{Name: "openai_codex", Client: secondary},
	}, WithMaxRetries(3))

	var traces []llm.StreamEvent
	_, err := client.ChatStream(context.Background(), &llm.ChatRequest{}, func(ev llm.StreamEvent) error {
		if ev.Type == llm.StreamEventProviderTrace && ev.Phase != "provider_selected" {
			traces = append(traces, ev)
		}
		return nil
	})

	if err == nil || !llm.IsUnsafeForRetry(err) {
		t.Fatalf("err = %v, want unsafe-for-retry error", err)
	}
	if strings.Contains(err.Error(), "native tools observed") || !strings.Contains(err.Error(), "claude_code failed after its own tools already ran") {
		t.Fatalf("err = %q, want readable provider failure", err.Error())
	}
	if primary.calls != 1 || secondary.calls != 0 {
		t.Fatalf("calls primary=%d secondary=%d, want 1 and 0", primary.calls, secondary.calls)
	}
	if len(traces) != 1 {
		t.Fatalf("trace count = %d, want 1: %+v", len(traces), traces)
	}
	trace := traces[0]
	if trace.Provider != "claude_code" || trace.Model != "opus" || trace.Phase != "attempt_failed_partial" {
		t.Fatalf("trace = %+v, want claude_code/opus attempt_failed_partial", trace)
	}
	if !strings.Contains(trace.Reason, "exit status 1") {
		t.Fatalf("trace reason = %q, want underlying error", trace.Reason)
	}
}
