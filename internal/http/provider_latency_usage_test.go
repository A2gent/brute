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

func TestProviderLatencyUsageEndpoint(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	if err := store.SaveSession(&storage.Session{ID: "s", AgentID: "build", Status: "completed", CreatedAt: now, UpdatedAt: now,
		Messages: []storage.Message{{ID: "a", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{
			"llm_provider": "lmstudio", "llm_duration_ms": 1500, "llm_ttft_ms": 200,
			"llm_usage":     map[string]interface{}{"input_tokens": 12, "output_tokens": 3},
			"runtime_tools": map[string]interface{}{"t1": map[string]interface{}{"name": "Bash", "duration_ms": 70}},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: config.DefaultConfig(), store: store}
	router := chi.NewRouter()
	router.Get("/providers/{providerType}/usage/latency", s.handleProviderLatencyUsage)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	rec := get("/providers/lmstudio/usage/latency?days=1")
	var resp ProviderLatencyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if len(resp.Runs) != 1 || resp.Runs[0].DurationMS != 1500 || resp.Runs[0].TTFTMS == nil || *resp.Runs[0].TTFTMS != 200 {
		t.Fatalf("runs = %+v", resp.Runs)
	}
	if len(resp.Tools) != 1 || resp.Tools[0].Name != "Bash" || resp.Tools[0].DurationMS != 70 {
		t.Fatalf("tools = %+v", resp.Tools)
	}
	if rec := get("/providers/nope/usage/latency"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown provider status = %d", rec.Code)
	}
}
