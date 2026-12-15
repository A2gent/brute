package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

func TestHourlyTokenUsageSpreadsLongRuns(t *testing.T) {
	hour := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	samples := []storage.TokenUsageSample{
		{StartedAt: hour.Add(30 * time.Minute), CompletedAt: hour.Add(150 * time.Minute), InputTokens: 400, CachedInputTokens: 200, OutputTokens: 40},
		{StartedAt: hour.Add(5 * time.Minute), CompletedAt: hour.Add(5 * time.Minute), InputTokens: 7, OutputTokens: 1},
		{StartedAt: hour.Add(-time.Hour), CompletedAt: hour.Add(time.Hour), InputTokens: 100},
	}

	buckets := hourlyTokenUsage(samples, hour)

	want := []ProviderTokenUsageBucket{
		{Start: hour, InputTokens: 157, CachedInputTokens: 50, OutputTokens: 11},
		{Start: hour.Add(time.Hour), InputTokens: 200, CachedInputTokens: 100, OutputTokens: 20},
		{Start: hour.Add(2 * time.Hour), InputTokens: 100, CachedInputTokens: 50, OutputTokens: 10},
	}
	if len(buckets) != len(want) {
		t.Fatalf("buckets = %+v", buckets)
	}
	for i := range want {
		if buckets[i] != want[i] {
			t.Fatalf("bucket %d = %+v, want %+v", i, buckets[i], want[i])
		}
	}
}

func TestProviderTokenUsageEndpoint(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	if err := store.SaveSession(&storage.Session{ID: "s", AgentID: "build", Status: "completed", CreatedAt: now, UpdatedAt: now,
		Messages: []storage.Message{{ID: "a", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{
			"llm_provider": "lmstudio", "llm_usage": map[string]interface{}{"input_tokens": 12, "output_tokens": 3},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: config.DefaultConfig(), store: store}
	router := chi.NewRouter()
	router.Get("/providers/{providerType}/usage/tokens", s.handleProviderTokenUsage)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	rec := get("/providers/lmstudio/usage/tokens?days=1")
	var resp ProviderTokenUsageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if len(resp.Buckets) != 1 || resp.Buckets[0].InputTokens != 12 || resp.Buckets[0].OutputTokens != 3 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if rec := get("/providers/lmstudio/usage/tokens?days=0"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid days status = %d", rec.Code)
	}
}
