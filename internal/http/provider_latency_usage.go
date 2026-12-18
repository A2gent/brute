package http

import (
	"net/http"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

const providerLatencyMaxDays = 90

type ProviderLatencyRun struct {
	StartedAt         time.Time `json:"started_at"`
	CompletedAt       time.Time `json:"completed_at"`
	Model             string    `json:"model,omitempty"`
	DurationMS        int64     `json:"duration_ms"`
	APIDurationMS     int64     `json:"api_duration_ms,omitempty"`
	TTFTMS            *int64    `json:"ttft_ms,omitempty"`
	Turns             int       `json:"turns,omitempty"`
	InputTokens       int64     `json:"input_tokens"`
	CachedInputTokens int64     `json:"cached_input_tokens"`
	OutputTokens      int64     `json:"output_tokens"`
}

type ProviderLatencyTool struct {
	Name       string    `json:"name"`
	At         time.Time `json:"at"`
	DurationMS int64     `json:"duration_ms"`
	IsError    bool      `json:"is_error,omitempty"`
}

type ProviderLatencyResponse struct {
	Provider string                `json:"provider"`
	Runs     []ProviderLatencyRun  `json:"runs"`
	Tools    []ProviderLatencyTool `json:"tools"`
}

func (s *Server) handleProviderLatencyUsage(w http.ResponseWriter, r *http.Request) {
	providerRef := config.NormalizeProviderRef(chi.URLParam(r, "providerType"))
	if config.GetProviderDefinitionForRef(providerRef) == nil {
		s.errorResponse(w, http.StatusNotFound, "Unknown provider")
		return
	}
	days, err := usageHistoryDays(r)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	days = min(days, providerLatencyMaxDays)
	store, ok := s.store.(storage.LatencyUsageStore)
	if !ok {
		s.errorResponse(w, http.StatusNotImplemented, "Latency usage is not supported by this store")
		return
	}
	runs, tools, err := store.ListLatencySamples(providerRef, time.Now().Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to load latency usage: "+err.Error())
		return
	}
	resp := ProviderLatencyResponse{Provider: providerRef, Runs: make([]ProviderLatencyRun, 0, len(runs)), Tools: make([]ProviderLatencyTool, 0, len(tools))}
	for _, run := range runs {
		resp.Runs = append(resp.Runs, ProviderLatencyRun(run))
	}
	for _, tool := range tools {
		resp.Tools = append(resp.Tools, ProviderLatencyTool(tool))
	}
	s.jsonResponse(w, http.StatusOK, resp)
}
