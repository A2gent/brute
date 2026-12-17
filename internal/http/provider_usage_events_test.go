package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
)

func TestProviderUsageEventsSendsInitialUsageOnceUntilChanged(t *testing.T) {
	t.Setenv("A2GENT_PARENT_PROXY_URL", "")
	prevTypes, prevInterval := providerUsageEventTypes, providerUsageEventsInterval
	providerUsageEventTypes = []config.ProviderType{config.ProviderOpenAI, config.ProviderOpenRouter}
	providerUsageEventsInterval = 10 * time.Millisecond
	t.Cleanup(func() { providerUsageEventTypes, providerUsageEventsInterval = prevTypes, prevInterval })
	t.Setenv("OPENROUTER_API_KEY", "")

	server := &Server{config: &config.Config{Providers: map[string]config.Provider{
		string(config.ProviderOpenAI): {APIKey: "sk-test"},
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	server.handleProviderUsageEvents(rec, httptest.NewRequest(http.MethodGet, "/providers/usage/events", nil).WithContext(ctx))

	body := rec.Body.String()
	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	if n := strings.Count(body, "event: usage\n"); n != 1 {
		t.Fatalf("usage frames = %d, want 1; body:\n%s", n, body)
	}
	if !strings.Contains(body, `"provider":"openai"`) || strings.Contains(body, `"provider":"openrouter"`) {
		t.Fatalf("unexpected usage payload:\n%s", body)
	}
}
