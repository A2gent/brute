package http

import (
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/storage"
	"github.com/go-chi/chi/v5"
)

type ProviderTokenUsageBucket struct {
	Start             time.Time `json:"start"`
	InputTokens       int64     `json:"input_tokens"`
	CachedInputTokens int64     `json:"cached_input_tokens"`
	OutputTokens      int64     `json:"output_tokens"`
}

type ProviderTokenUsageResponse struct {
	Provider string                     `json:"provider"`
	Buckets  []ProviderTokenUsageBucket `json:"buckets"`
}

func (s *Server) handleProviderTokenUsage(w http.ResponseWriter, r *http.Request) {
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
	store, ok := s.store.(storage.TokenUsageStore)
	if !ok {
		s.errorResponse(w, http.StatusNotImplemented, "Token usage is not supported by this store")
		return
	}
	since := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Truncate(time.Hour)
	samples, err := store.ListTokenUsageSamples(providerRef, since)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to load token usage: "+err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, ProviderTokenUsageResponse{Provider: providerRef, Buckets: hourlyTokenUsage(samples, since)})
}

// hourlyTokenUsage spreads each response evenly over its run time. CLI providers report
// one total for a run that can last hours; booking it all at completion would show a
// false spike in the last hour.
func hourlyTokenUsage(samples []storage.TokenUsageSample, since time.Time) []ProviderTokenUsageBucket {
	type totals struct{ input, cached, output float64 }
	byHour := map[time.Time]*totals{}
	add := func(hour time.Time, sample storage.TokenUsageSample, share float64) {
		if hour.Before(since) {
			return
		}
		bucket := byHour[hour]
		if bucket == nil {
			bucket = &totals{}
			byHour[hour] = bucket
		}
		bucket.input += float64(sample.InputTokens) * share
		bucket.cached += float64(sample.CachedInputTokens) * share
		bucket.output += float64(sample.OutputTokens) * share
	}
	for _, sample := range samples {
		start, end := sample.StartedAt.UTC(), sample.CompletedAt.UTC()
		duration := end.Sub(start)
		if duration <= 0 {
			add(end.Truncate(time.Hour), sample, 1)
			continue
		}
		for from := start; from.Before(end); {
			hour := from.Truncate(time.Hour)
			to := hour.Add(time.Hour)
			if to.After(end) {
				to = end
			}
			add(hour, sample, float64(to.Sub(from))/float64(duration))
			from = to
		}
	}

	buckets := make([]ProviderTokenUsageBucket, 0, len(byHour))
	for hour, bucket := range byHour {
		buckets = append(buckets, ProviderTokenUsageBucket{
			Start:             hour,
			InputTokens:       int64(math.Round(bucket.input)),
			CachedInputTokens: int64(math.Round(bucket.cached)),
			OutputTokens:      int64(math.Round(bucket.output)),
		})
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].Start.Before(buckets[j].Start) })
	return buckets
}
