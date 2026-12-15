package storage

import (
	"testing"
	"time"
)

func TestListTokenUsageSamplesFiltersByProviderAndTime(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	started := now.Add(-2 * time.Hour)
	usage := func(input int) map[string]interface{} {
		return map[string]interface{}{"input_tokens": input, "cached_input_tokens": 5, "output_tokens": 3}
	}
	row := &Session{ID: "tokens", AgentID: "build", Status: "completed", CreatedAt: now, UpdatedAt: now,
		Messages: []Message{
			{ID: "match", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{"llm_provider": "anthropic", "llm_usage": usage(10), "llm_started_at": started.UTC().Format(time.RFC3339Nano)}},
			{ID: "provenance", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{"llm_provenance": map[string]interface{}{"provider": "anthropic"}, "llm_usage": usage(20)}},
			{ID: "other", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{"llm_provider": "openai_codex", "llm_usage": usage(40)}},
			{ID: "old", Role: "assistant", Timestamp: now.Add(-25 * time.Hour), Metadata: map[string]interface{}{"llm_provider": "anthropic", "llm_usage": usage(80)}},
			{ID: "no-metadata", Role: "assistant", Timestamp: now},
			{ID: "no-usage", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{"llm_provider": "anthropic"}},
		},
	}
	if err := store.SaveSession(row); err != nil {
		t.Fatal(err)
	}

	samples, err := store.ListTokenUsageSamples("anthropic", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	byInput := map[int64]TokenUsageSample{}
	for _, sample := range samples {
		byInput[sample.InputTokens] = sample
	}
	if len(samples) != 2 {
		t.Fatalf("samples = %+v, want the two recent anthropic ones", samples)
	}
	if got := byInput[10]; !got.StartedAt.Equal(started) || got.CachedInputTokens != 5 || got.OutputTokens != 3 {
		t.Fatalf("unexpected timed sample: %+v", got)
	}
	if got := byInput[20]; !got.StartedAt.Equal(got.CompletedAt) {
		t.Fatalf("sample without start time must be a single point: %+v", got)
	}
}
