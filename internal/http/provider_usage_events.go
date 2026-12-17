package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
)

var (
	providerUsageEventsInterval  = 60 * time.Second
	providerUsageEventsHeartbeat = 15 * time.Second
	providerUsageEventsRunDelay  = 3 * time.Second
)

var providerUsageEventTypes = []config.ProviderType{
	config.ProviderAnthropic,
	config.ProviderOpenAICodex,
	config.ProviderCursor,
	config.ProviderOpenRouter,
	config.ProviderGoogle,
	config.ProviderOpenAI,
}

func (s *Server) providerUsageEventSnapshot(ctx context.Context) []ProviderUsageResponse {
	usages := make([]ProviderUsageResponse, 0, len(providerUsageEventTypes))
	for _, providerType := range providerUsageEventTypes {
		if providerType == config.ProviderGoogle && !s.config.GoogleUsesAntigravity() {
			continue
		}
		if !s.providerConfiguredForUse(providerType) {
			continue
		}
		usage := s.providerUsageStatus(ctx, providerType)
		if ctx.Err() != nil {
			return usages
		}
		if usage.Status == providerUsageStatusUnsupported || usage.Status == providerUsageStatusNotConfigured {
			continue
		}
		if !s.parentProxyAvailable() {
			s.usageHistory.record(usage, time.Now())
		}
		usages = append(usages, usage)
	}
	return usages
}

func (s *Server) handleProviderUsageEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		s.errorResponse(w, http.StatusInternalServerError, "Streaming is not supported by the server")
		return
	}

	ctx := r.Context()
	sent := map[string]string{}
	publish := func() bool {
		for _, usage := range s.providerUsageEventSnapshot(ctx) {
			payload, err := json.Marshal(usage)
			if err != nil {
				continue
			}
			usage.CheckedAt = ""
			key, _ := json.Marshal(usage)
			if sent[usage.Provider] == string(key) {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: usage\ndata: %s\n\n", payload); err != nil {
				return false
			}
			flusher.Flush()
			sent[usage.Provider] = string(key)
		}
		return ctx.Err() == nil
	}

	if _, err := fmt.Fprint(w, ":connected\n\n"); err != nil {
		return
	}
	flusher.Flush()
	if !publish() {
		return
	}

	runEvents, unsubscribe := s.SubscribeSessionCatalogEvents("")
	defer unsubscribe()
	ticker := time.NewTicker(providerUsageEventsInterval)
	defer ticker.Stop()
	heartbeat := time.NewTicker(providerUsageEventsHeartbeat)
	defer heartbeat.Stop()
	var runDone <-chan time.Time

	for {
		select {
		case event, ok := <-runEvents:
			if !ok {
				runEvents = nil
				continue
			}
			switch session.Status(event.Status) {
			case session.StatusCompleted, session.StatusFailed, session.StatusInputRequired:
				if runDone == nil {
					runDone = time.After(providerUsageEventsRunDelay)
				}
			}
		case <-runDone:
			runDone = nil
			if !publish() {
				return
			}
		case <-ticker.C:
			if !publish() {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ":heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-ctx.Done():
			return
		}
	}
}
