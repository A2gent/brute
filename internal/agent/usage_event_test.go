package agent

import (
	"context"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/tools"
)

func TestRunEmitsCumulativeUsage(t *testing.T) {
	sm, sess := newProvisionalTestSession(t)
	final := llm.TokenUsage{InputTokens: 200, CachedInputTokens: 50, OutputTokens: 20}
	mock := &mockStreamingLLM{
		streamEvents: []llm.StreamEvent{{Type: llm.StreamEventUsage, Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 5}}},
		response:     &llm.ChatResponse{Content: "ok", Usage: final},
	}
	var got []llm.TokenUsage
	if _, _, err := New(Config{MaxSteps: 3}, mock, tools.NewManager(t.TempDir()), sm).RunWithEvents(context.Background(), sess, "hi", func(ev Event) {
		if ev.Type == EventUsage {
			got = append(got, ev.Usage)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].InputTokens != 100 || got[0].OutputTokens != 5 || got[1] != final {
		t.Fatalf("usage events = %+v, want in-flight usage then the final total", got)
	}
}
