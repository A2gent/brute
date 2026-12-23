package agent

import (
	"context"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

type cancellingLLM struct{ cancel context.CancelFunc }

func (c cancellingLLM) Chat(ctx context.Context, _ *llm.ChatRequest) (*llm.ChatResponse, error) {
	c.cancel()
	return nil, ctx.Err()
}

func TestRunCancelledDuringLLMCallIsPausedNotFailed(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sm := session.NewManager(store)
	var saved []session.Status
	sess, err := sm.Create("test-agent")
	if err != nil {
		t.Fatal(err)
	}
	sm.SetChangeListener(func(c session.Change) {
		if c.Session != nil {
			saved = append(saved, c.Session.Status)
		}
	})
	sess.AddUserMessage("hi")
	ctx, cancel := context.WithCancel(t.Context())
	ag := New(Config{MaxSteps: 2}, cancellingLLM{cancel}, tools.NewManager(t.TempDir()), sm)
	if _, _, err := ag.Run(ctx, sess, "hi"); err == nil {
		t.Fatal("expected a cancellation error")
	}
	for _, status := range saved {
		if status == session.StatusFailed {
			t.Fatalf("cancelled run was saved as failed: %v", saved)
		}
	}
	if sess.Status != session.StatusPaused {
		t.Fatalf("status = %s, want paused", sess.Status)
	}
}
