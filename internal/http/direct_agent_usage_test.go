package http

import (
	"context"
	"net/http"
	"testing"

	"github.com/A2gent/brute/internal/session"
)

func TestDirectAgentUsageIsLiveOnParentAndReplacedByFinalTotals(t *testing.T) {
	child := &questionDirectChild{status: string(session.StatusCompleted)}
	final := UsageResponse{InputTokens: 3000, CachedInputTokens: 2000, OutputTokens: 90}
	child.stream = func(_ int, w http.ResponseWriter) {
		writeQuestionStreamEvents(w,
			ChatStreamEvent{Type: "usage", Usage: &UsageResponse{InputTokens: 1000, CachedInputTokens: 400, OutputTokens: 30}},
			ChatStreamEvent{Type: "usage", Usage: &final},
			ChatStreamEvent{Type: "step_completed"},
			ChatStreamEvent{Type: "done", Content: "ok", Status: "completed", Usage: &final},
		)
	}
	s, sess := newDirectAgentQuestionTest(t, child)
	live := 0
	resp, err := s.runDirectAgentTurn(context.Background(), sess, "work", func(event ChatStreamEvent) {
		if event.Type == "usage" {
			t.Error("child usage event leaked to the parent stream")
		}
		if event.Type == "step_completed" {
			stored, err := s.sessionManager.Get(sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			live = sessionTotalTokens(stored)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if live != 1090 {
		t.Fatalf("live parent tokens = %d, want 1090", live)
	}
	appendDirectAgentReply(sess, resp)
	if err := s.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	stored, err := s.sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionTotalTokens(stored); got != 1090 {
		t.Fatalf("final parent tokens = %d, want 1090 without double counting", got)
	}
}
