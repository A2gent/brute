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

func TestCallLLMProvisionalUsageMatchesPersistedTotalsAndIsCleared(t *testing.T) {
	sm, sess := newProvisionalTestSession(t)
	metadataSetFloat(sess, metadataCurrentContextTokens, 1000)
	final := llm.TokenUsage{InputTokens: 2600, CachedInputTokens: 900, OutputTokens: 70, ContextTokens: 1400}
	mock := &mockStreamingLLM{
		streamEvents: []llm.StreamEvent{
			{Type: llm.StreamEventUsage, Usage: llm.TokenUsage{InputTokens: 1200, OutputTokens: 30, ContextTokens: 1200}},
			{Type: llm.StreamEventUsage, Usage: final},
			{Type: llm.StreamEventContentDelta, ContentDelta: "x"},
		},
		response: &llm.ChatResponse{Content: "x", Usage: final},
	}
	ag := New(Config{}, mock, nil, sm)

	live := map[string]interface{}{}
	persistedInput := 0.0
	if _, _, err := ag.callLLM(context.Background(), sess, &llm.ChatRequest{}, 1, func(Event) {
		for key, value := range sess.Metadata {
			live[key] = value
		}
		persisted, err := sm.Get(sess.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		persistedInput = metadataFloat(persisted.Metadata, metadataProvisionalInputTokens)
	}); err != nil {
		t.Fatalf("callLLM: %v", err)
	}
	if persistedInput != 200 {
		t.Fatalf("persisted provisional input during stream = %v, want 200 (second usage throttled)", persistedInput)
	}
	if after, err := sm.Get(sess.ID); err != nil || metadataFloat(after.Metadata, metadataProvisionalInputTokens) != 0 {
		t.Fatalf("provisional input persisted after completion: %v", err)
	}
	for key, want := range map[string]float64{
		metadataProvisionalInputTokens:  400,
		metadataProvisionalOutputTokens: 70,
		metadataProvisionalCachedTokens: 900,
		metadataProvisionalBilledTokens: 2600,
	} {
		if got := metadataFloat(live, key); got != want {
			t.Fatalf("%s during stream = %v, want %v", key, got, want)
		}
		if _, ok := sess.Metadata[key]; ok {
			t.Fatalf("%s left after completion", key)
		}
	}

	ag.addTokenUsageMetadata(sess, final)
	if in, out := metadataFloat(sess.Metadata, metadataTotalInputTokens), metadataFloat(sess.Metadata, metadataTotalOutputTokens); in != 400 || out != 70 {
		t.Fatalf("persisted totals = %v/%v, want 400/70 (same as provisional)", in, out)
	}
}

func TestCallLLMProvisionalSaveKeepsOutOfBandSessionWrites(t *testing.T) {
	sm, sess := newProvisionalTestSession(t)
	mock := &mockStreamingLLM{
		streamEvents: []llm.StreamEvent{
			{Type: llm.StreamEventContentDelta, ContentDelta: strings.Repeat("a", 40)},
			{Type: llm.StreamEventContentDelta, ContentDelta: strings.Repeat("b", 40)},
		},
		response: &llm.ChatResponse{Content: "x"},
	}
	ag := New(Config{}, mock, nil, sm)

	injected := false
	if _, _, err := ag.callLLM(context.Background(), sess, &llm.ChatRequest{}, 1, func(Event) {
		if injected {
			return
		}
		injected = true
		if _, err := sm.InjectUserMessage(sess.ID, "note during run", nil); err != nil {
			t.Fatalf("inject: %v", err)
		}
		if err := sm.SetPendingQuestion(sess.ID, &session.QuestionData{Question: "pick one?"}); err != nil {
			t.Fatalf("pending question: %v", err)
		}
		if err := sm.SetSessionStatus(sess.ID, string(session.StatusInputRequired)); err != nil {
			t.Fatalf("status: %v", err)
		}
		if err := sm.SetSessionTaskProgress(sess.ID, "- [x] step"); err != nil {
			t.Fatalf("task progress: %v", err)
		}
	}); err != nil {
		t.Fatalf("callLLM: %v", err)
	}

	stored, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	foundNote := false
	for _, msg := range stored.Messages {
		if msg.Content == "note during run" {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatal("injected user message lost")
	}
	if stored.Status != session.StatusInputRequired {
		t.Fatalf("status = %q, want input_required", stored.Status)
	}
	if _, ok := stored.Metadata["pending_question"]; !ok {
		t.Fatal("pending_question lost")
	}
	if stored.TaskProgress != "- [x] step" {
		t.Fatalf("task_progress = %q", stored.TaskProgress)
	}
	if _, ok := stored.Metadata[metadataProvisionalOutputTokens]; ok {
		t.Fatal("provisional value left after completion")
	}
}
