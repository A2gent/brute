package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func newProvisionalTestSession(t *testing.T) (*session.Manager, *session.Session) {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	sm := session.NewManager(store)
	sess, err := sm.Create("agent")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return sm, sess
}

func TestCallLLMProvisionalOutputTokensVisibleDuringStreamAndClearedAfter(t *testing.T) {
	sm, sess := newProvisionalTestSession(t)
	mock := &mockStreamingLLM{
		streamEvents: []llm.StreamEvent{{Type: llm.StreamEventContentDelta, ContentDelta: strings.Repeat("a", 40)}},
		response:     &llm.ChatResponse{Content: "x", Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 7}},
	}
	ag := New(Config{}, mock, nil, sm)

	seen := -1.0
	_, _, err := ag.callLLM(context.Background(), sess, &llm.ChatRequest{}, 1, func(ev Event) {
		seen = metadataFloat(sess.Metadata, metadataProvisionalOutputTokens)
	})
	if err != nil {
		t.Fatalf("callLLM: %v", err)
	}
	if seen != 10 {
		t.Fatalf("provisional during stream = %v, want 10", seen)
	}
	if _, ok := sess.Metadata[metadataProvisionalOutputTokens]; ok {
		t.Fatal("provisional value left after completion")
	}

	ag.addTokenUsageMetadata(sess, llm.TokenUsage{InputTokens: 100, OutputTokens: 7})
	if got := metadataFloat(sess.Metadata, metadataTotalOutputTokens); got != 7 {
		t.Fatalf("total_output_tokens = %v, want 7", got)
	}
}

func TestCallLLMClearsProvisionalOutputTokensOnError(t *testing.T) {
	sm, sess := newProvisionalTestSession(t)
	mock := &mockStreamingLLM{
		streamEvents: []llm.StreamEvent{{Type: llm.StreamEventContentDelta, ContentDelta: "partial text"}},
		streamErr:    errors.New("boom"),
	}
	ag := New(Config{}, mock, nil, sm)

	if _, _, err := ag.callLLM(context.Background(), sess, &llm.ChatRequest{}, 1, nil); err == nil {
		t.Fatal("expected error")
	}
	if _, ok := sess.Metadata[metadataProvisionalOutputTokens]; ok {
		t.Fatal("provisional value left after error")
	}
	stored, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, ok := stored.Metadata[metadataProvisionalOutputTokens]; ok {
		t.Fatal("provisional value persisted after error")
	}
}

func TestProvisionalOutputTokensPersistsThrottled(t *testing.T) {
	sm, sess := newProvisionalTestSession(t)
	p := newProvisionalOutputTokens(sm, sess)
	p.add(strings.Repeat("a", 80))
	p.add(strings.Repeat("a", 80))

	stored, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := metadataFloat(stored.Metadata, metadataProvisionalOutputTokens); got != 20 {
		t.Fatalf("persisted provisional = %v, want 20 (second add throttled)", got)
	}
	p.clear()
	stored, _ = sm.Get(sess.ID)
	if _, ok := stored.Metadata[metadataProvisionalOutputTokens]; ok {
		t.Fatal("provisional persisted after clear")
	}
}
