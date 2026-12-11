package http

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
)

func TestOpenAICodexUsageURLUsesChatGPTWhamUsageEndpoint(t *testing.T) {
	got, err := openAICodexUsageURL("https://chatgpt.com/backend-api/codex")
	if err != nil {
		t.Fatalf("openAICodexUsageURL returned error: %v", err)
	}
	want := "https://chatgpt.com/backend-api/wham/usage"
	if got != want {
		t.Fatalf("openAICodexUsageURL = %q, want %q", got, want)
	}
}

func TestOpenAICodexUsageBarsOmitsPerModelLimits(t *testing.T) {
	payload := codexUsageRateLimitResponse{
		PlanType: "plus",
		RateLimit: &codexUsageRateLimitDetails{
			Allowed:       true,
			PrimaryWindow: &codexUsageWindow{UsedPercent: 10},
		},
		AdditionalRateLimits: []codexUsageAdditionalLimit{
			{
				LimitName: "gpt-5.3-codex-spark",
				RateLimit: &codexUsageRateLimitDetails{
					Allowed:       true,
					PrimaryWindow: &codexUsageWindow{UsedPercent: 80},
				},
			},
			{
				LimitName: "gpt-5.3-codex",
				RateLimit: &codexUsageRateLimitDetails{
					Allowed:       true,
					PrimaryWindow: &codexUsageWindow{UsedPercent: 20},
				},
			},
		},
	}

	bars := openAICodexUsageBars(payload)
	if len(bars) != 1 {
		t.Fatalf("usage bars length = %d, want 1 (general Codex only): %+v", len(bars), bars)
	}
	if bars[0].Label != "Codex 5h" {
		t.Fatalf("unexpected first bar: %+v", bars[0])
	}

	text := formatOpenAICodexUsage(payload)
	if strings.Contains(strings.ToLower(text), "gpt-5.3-codex") {
		t.Fatalf("formatted usage should omit per-model limits, got %q", text)
	}
	if !strings.Contains(text, "Codex:") {
		t.Fatalf("formatted usage should keep general Codex limit, got %q", text)
	}
}

func TestFetchOpenAICodexUsageSendsOAuthHeadersAndParsesPayload(t *testing.T) {
	accessToken := codexTestJWT(t, "acc_123")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/wham/usage" {
			t.Fatalf("path = %q, want /backend-api/wham/usage", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+accessToken {
			t.Fatalf("Authorization = %q", got)
		}
		if got := r.Header.Get("ChatGPT-Account-Id"); got != "acc_123" {
			t.Fatalf("ChatGPT-Account-Id = %q, want acc_123", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"plan_type":"plus",
			"rate_limit":{
				"allowed":true,
				"limit_reached":false,
				"primary_window":{"used_percent":25,"limit_window_seconds":18000,"reset_after_seconds":3600,"reset_at":1800000000},
				"secondary_window":{"used_percent":50,"limit_window_seconds":604800,"reset_after_seconds":86400,"reset_at":1800086400}
			},
			"credits":{"has_credits":false,"unlimited":false,"balance":"0"},
			"rate_limit_reset_credits":{"available_count":2}
		}`))
	}))
	defer server.Close()

	payload, err := fetchOpenAICodexUsage(context.Background(), server.Client(), server.URL+"/backend-api/codex", accessToken)
	if err != nil {
		t.Fatalf("fetchOpenAICodexUsage returned error: %v", err)
	}
	if payload.PlanType != "plus" || payload.RateLimit == nil || payload.RateLimit.PrimaryWindow == nil {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	bars := openAICodexUsageBars(payload)
	if len(bars) != 2 {
		t.Fatalf("usage bars length = %d, want 2: %+v", len(bars), bars)
	}
	if bars[0].Label != "Codex 5h" || bars[0].UsedPercent != 25 || bars[0].LeftPercent != 75 {
		t.Fatalf("unexpected primary usage bar: %+v", bars[0])
	}
	if bars[1].Label != "Codex weekly" || bars[1].UsedPercent != 50 || bars[1].LeftPercent != 50 {
		t.Fatalf("unexpected secondary usage bar: %+v", bars[1])
	}

	text := formatOpenAICodexUsage(payload)
	for _, want := range []string{"Plan: plus", "Codex: allowed", "75% left", "50% left", "Credits balance: 0", "Reset credits: 2 available"} {
		if !strings.Contains(text, want) {
			t.Fatalf("formatted usage %q does not contain %q", text, want)
		}
	}
}

func TestOpenRouterUsageStatusReturnsCredits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/credits" {
			t.Fatalf("path = %q, want /v1/credits", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-openrouter-key" {
			t.Fatalf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total_credits":10,"total_usage":2.5}}`))
	}))
	defer server.Close()

	s := &Server{config: config.DefaultConfig()}
	s.config.Providers[string(config.ProviderOpenRouter)] = config.Provider{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-openrouter-key",
	}
	usage := s.providerUsageStatus(context.Background(), config.ProviderOpenRouter)
	if usage.Status != providerUsageStatusAvailable {
		t.Fatalf("status = %q, want %q: %+v", usage.Status, providerUsageStatusAvailable, usage)
	}
	if len(usage.UsageBars) != 1 || usage.UsageBars[0].LeftPercent != 75 || usage.UsageBars[0].Status != "ok" {
		t.Fatalf("unexpected usage bars: %+v", usage.UsageBars)
	}
	if !strings.Contains(usage.UsageLeftText, "Credits remaining: 7.5") {
		t.Fatalf("unexpected usage text: %q", usage.UsageLeftText)
	}
}

func TestHealthMarksDockerSafeOpenRouterOfflineWhenCreditsExhausted(t *testing.T) {
	creditsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/credits" {
			t.Fatalf("path = %q, want /v1/credits", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total_credits":5,"total_usage":5}}`))
	}))
	defer creditsServer.Close()

	server, cleanup := newRequestLoggingTestServer(t)
	defer cleanup()
	server.config.ActiveProvider = string(config.ProviderOpenRouter)
	server.config.Providers[string(config.ProviderOpenRouter)] = config.Provider{
		BaseURL: creditsServer.URL + "/v1",
		APIKey:  "test-openrouter-key",
	}
	t.Setenv("A2GENT_PARENT_PROXY_URL", "http://parent.example/v1")

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	server.handleHealth(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to parse health body: %v", err)
	}
	if body["status"] != "offline" || body["reason"] != "openrouter_usage_limit_reached" {
		t.Fatalf("unexpected health body: %+v", body)
	}
	if !strings.Contains(rec.Body.String(), "OpenRouter credits") || !strings.Contains(rec.Body.String(), "provider_usage") {
		t.Fatalf("expected OpenRouter usage details in health body: %s", rec.Body.String())
	}
}

func TestProviderUsageStatusForAnthropicReturnsCachedRateLimits(t *testing.T) {
	server := newAnthropicUsageTestServer(t)
	cachePath := filepath.Join(t.TempDir(), "claude-rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 37, "resets_at": 4102444800},
			"seven_day": {"used_percentage": 12, "resets_at": 4103049600}
		}
	}`, time.Now())
	t.Setenv("AAGENT_CLAUDE_RATE_LIMITS_PATH", cachePath)

	usage := server.providerUsageStatus(context.Background(), config.ProviderAnthropic)
	if usage.Status != providerUsageStatusAvailable {
		t.Fatalf("status = %q, want %q: %+v", usage.Status, providerUsageStatusAvailable, usage)
	}
	if usage.Source != anthropicUsageSource {
		t.Fatalf("source = %q, want %q", usage.Source, anthropicUsageSource)
	}
	if len(usage.UsageBars) != 2 {
		t.Fatalf("usage bars length = %d, want 2: %+v", len(usage.UsageBars), usage.UsageBars)
	}
	if usage.UsageBars[0].Label != "Claude 5h" || usage.UsageBars[0].UsedPercent != 37 || usage.UsageBars[0].LeftPercent != 63 {
		t.Fatalf("unexpected 5h usage bar: %+v", usage.UsageBars[0])
	}
	if usage.UsageBars[1].Label != "Claude weekly" || usage.UsageBars[1].UsedPercent != 12 || usage.UsageBars[1].LeftPercent != 88 {
		t.Fatalf("unexpected weekly usage bar: %+v", usage.UsageBars[1])
	}
	if usage.UsageBars[0].ResetText == "" || usage.UsageBars[1].ResetText == "" {
		t.Fatalf("expected reset text on all bars: %+v", usage.UsageBars)
	}
	if !strings.Contains(usage.UsageLeftText, "5h 63% left") || !strings.Contains(usage.UsageLeftText, "weekly 88% left") {
		t.Fatalf("expected usage summary in %q", usage.UsageLeftText)
	}
	if usage.CheckedAt == "" {
		t.Fatal("expected checked_at to be set from cache snapshot")
	}
}

func TestProviderUsageEndpointSupportsConfiguredCustomClaudeRef(t *testing.T) {
	server, cleanup := newRequestLoggingTestServer(t)
	defer cleanup()
	customRef := "anthropic:work"
	claudePath := filepath.Join(t.TempDir(), "claude-work")
	if err := os.WriteFile(claudePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.Providers[string(config.ProviderAnthropic)] = config.Provider{BinaryPath: filepath.Join(t.TempDir(), "missing-claude")}
	server.config.Providers[customRef] = config.Provider{Name: customRef, BinaryPath: claudePath}
	cachePath := filepath.Join(t.TempDir(), "claude-rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 37, "resets_at": 4102444800}
		}
	}`, time.Now())
	t.Setenv(claudeRateLimitsCachePathEnv, cachePath)

	req := httptest.NewRequest(http.MethodGet, "/providers/anthropic%3Awork/usage", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("custom Claude usage status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var usage ProviderUsageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &usage); err != nil {
		t.Fatalf("failed to parse custom Claude usage body: %v", err)
	}
	if usage.Provider != customRef || usage.Status != providerUsageStatusAvailable {
		t.Fatalf("unexpected custom Claude usage: %+v", usage)
	}
}

func TestProviderUsageStatusForAnthropicReturnsUnavailableWhenCacheMissing(t *testing.T) {
	server := newAnthropicUsageTestServer(t)
	cachePath := filepath.Join(t.TempDir(), "missing-rate-limits.json")
	t.Setenv("AAGENT_CLAUDE_RATE_LIMITS_PATH", cachePath)

	usage := server.providerUsageStatus(context.Background(), config.ProviderAnthropic)
	if usage.Status != providerUsageStatusUnavailable {
		t.Fatalf("status = %q, want %q", usage.Status, providerUsageStatusUnavailable)
	}
	if len(usage.UsageBars) != 0 {
		t.Fatalf("expected no usage bars for missing cache, got %+v", usage.UsageBars)
	}
	if !strings.Contains(usage.UsageLeftText, "not found") {
		t.Fatalf("expected missing-cache explanation, got %q", usage.UsageLeftText)
	}
}

func TestProviderUsageStatusForSubQPointsToConsole(t *testing.T) {
	server := newAnthropicUsageTestServer(t)

	usage := server.providerUsageStatus(context.Background(), config.ProviderSubQ)
	if usage.Status != providerUsageStatusUnavailable {
		t.Fatalf("status = %q, want %q", usage.Status, providerUsageStatusUnavailable)
	}
	if usage.Refreshable || len(usage.UsageBars) != 0 {
		t.Fatalf("expected a static answer without bars, got %+v", usage)
	}
	if !strings.Contains(usage.UsageLeftText, "console.subq.ai") {
		t.Fatalf("expected console pointer, got %q", usage.UsageLeftText)
	}
}

func TestProviderUsageStatusForAnthropicReturnsUnavailableWhenCacheIsStale(t *testing.T) {
	server := newAnthropicUsageTestServer(t)
	cachePath := filepath.Join(t.TempDir(), "stale-rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 37, "resets_at": 4102444800},
			"seven_day": {"used_percentage": 12, "resets_at": 4103049600}
		}
	}`, time.Now().Add(-48*time.Hour))
	t.Setenv("AAGENT_CLAUDE_RATE_LIMITS_PATH", cachePath)

	usage := server.providerUsageStatus(context.Background(), config.ProviderAnthropic)
	if usage.Status != providerUsageStatusUnavailable {
		t.Fatalf("status = %q, want %q", usage.Status, providerUsageStatusUnavailable)
	}
	if len(usage.UsageBars) != 0 {
		t.Fatalf("expected no usage bars for stale cache, got %+v", usage.UsageBars)
	}
	if !strings.Contains(usage.UsageLeftText, "stale") {
		t.Fatalf("expected stale-cache explanation, got %q", usage.UsageLeftText)
	}
}

func TestProviderUsageLimitReachedIgnoresElapsedReset(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	usage := ProviderUsageResponse{
		Status: providerUsageStatusAvailable,
		UsageBars: []ProviderUsageBar{{
			Label:       "Claude 5h",
			LeftPercent: 0,
			Status:      "limit_reached",
			ResetsAt:    now.Add(-time.Minute).Format(time.RFC3339),
			ResetText:   "resets in less than 1min",
		}},
	}
	if reached, detail := providerUsageLimitReached(usage, now); reached {
		t.Fatalf("expected elapsed reset to be non-fatal, got reached with detail %q", detail)
	}

	usage.UsageBars[0].ResetsAt = now.Add(time.Minute).Format(time.RFC3339)
	usage.UsageBars[0].ResetText = "resets in 1min"
	if reached, detail := providerUsageLimitReached(usage, now); !reached || !strings.Contains(detail, "Claude 5h") {
		t.Fatalf("expected future reset to be fatal, got reached=%v detail=%q", reached, detail)
	}
}

func TestFormatProviderUsageCountdown(t *testing.T) {
	if got := formatProviderUsageCountdown(3*24*time.Hour + 4*time.Hour + 50*time.Minute); got != "3 days 4h 50min" {
		t.Fatalf("countdown = %q, want %q", got, "3 days 4h 50min")
	}
	if got := formatProviderUsageCountdown(24 * time.Hour); got != "1 day" {
		t.Fatalf("countdown = %q, want %q", got, "1 day")
	}
	if got := formatProviderUsageCountdown(90 * time.Minute); got != "1h 30min" {
		t.Fatalf("countdown = %q, want %q", got, "1h 30min")
	}
}

func TestHealthReturnsOfflineForDockerSafeAnthropicLimitReached(t *testing.T) {
	server, cleanup := newRequestLoggingTestServer(t)
	defer cleanup()
	server.config.ActiveProvider = string(config.ProviderAnthropic)
	claudePath := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(claudePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.Providers[string(config.ProviderAnthropic)] = config.Provider{BinaryPath: claudePath}
	cachePath := filepath.Join(t.TempDir(), "claude-rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 100, "resets_at": 4102444800},
			"seven_day": {"used_percentage": 25, "resets_at": 4103049600}
		}
	}`, time.Now())
	t.Setenv("A2GENT_PARENT_PROXY_URL", "http://parent.example/v1")
	t.Setenv(claudeRateLimitsCachePathEnv, cachePath)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	server.handleHealth(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to parse health body: %v", err)
	}
	if body["status"] != "offline" || body["reason"] != "anthropic_usage_limit_reached" {
		t.Fatalf("unexpected health body: %+v", body)
	}
	if !strings.Contains(rec.Body.String(), "anthropic usage limit reached") || !strings.Contains(rec.Body.String(), "provider_usage") {
		t.Fatalf("expected usage details in health body: %s", rec.Body.String())
	}
}

func TestHealthReturnsOfflineForDockerSafeCustomClaudeLimitReached(t *testing.T) {
	server, cleanup := newRequestLoggingTestServer(t)
	defer cleanup()
	customRef := "anthropic:work"
	claudePath := filepath.Join(t.TempDir(), "claude-work")
	if err := os.WriteFile(claudePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.ActiveProvider = customRef
	server.config.Providers[string(config.ProviderAnthropic)] = config.Provider{BinaryPath: filepath.Join(t.TempDir(), "missing-claude")}
	server.config.Providers[customRef] = config.Provider{Name: customRef, BinaryPath: claudePath}
	cachePath := filepath.Join(t.TempDir(), "claude-rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 100, "resets_at": 4102444800}
		}
	}`, time.Now())
	t.Setenv("A2GENT_PARENT_PROXY_URL", "http://parent.example/v1")
	t.Setenv(claudeRateLimitsCachePathEnv, cachePath)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	server.handleHealth(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("custom Claude health status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to parse custom Claude health body: %v", err)
	}
	if body["provider"] != customRef || body["reason"] != "anthropic:work_usage_limit_reached" {
		t.Fatalf("unexpected custom Claude health body: %+v", body)
	}
	usage, ok := body["provider_usage"].(map[string]interface{})
	if !ok || usage["provider"] != customRef {
		t.Fatalf("health did not preserve custom Claude usage ref: %+v", body)
	}
}

func TestHealthMarksDockerSafeCodexOfflineWhenUsageLimitReached(t *testing.T) {
	usageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wham/usage" {
			t.Fatalf("unexpected usage path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"plan_type":"plus",
			"rate_limit":{
				"allowed":false,
				"limit_reached":true,
				"primary_window":{"used_percent":100,"reset_at":4102444800}
			}
		}`))
	}))
	defer usageServer.Close()

	server, cleanup := newRequestLoggingTestServer(t)
	defer cleanup()
	server.config.ActiveProvider = string(config.ProviderOpenAICodex)
	server.config.Providers[string(config.ProviderOpenAICodex)] = config.Provider{
		BaseURL: usageServer.URL,
		OAuth:   &config.OAuthConfig{AccessToken: "header.payload.signature"},
	}
	t.Setenv("A2GENT_PARENT_PROXY_URL", "http://parent.example/v1")

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	server.handleHealth(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to parse health body: %v", err)
	}
	if body["status"] != "offline" || body["reason"] != "openai_codex_usage_limit_reached" {
		t.Fatalf("unexpected health body: %+v", body)
	}
	if !strings.Contains(rec.Body.String(), "openai_codex usage limit reached") || !strings.Contains(rec.Body.String(), "provider_usage") {
		t.Fatalf("expected usage details in health body: %s", rec.Body.String())
	}
}

func TestHealthStaysOKForDockerSafeAnthropicWhenUsageUnavailable(t *testing.T) {
	server, cleanup := newRequestLoggingTestServer(t)
	defer cleanup()
	server.config.ActiveProvider = string(config.ProviderAnthropic)
	t.Setenv("A2GENT_PARENT_PROXY_URL", "http://parent.example/v1")
	t.Setenv(claudeRateLimitsCachePathEnv, filepath.Join(t.TempDir(), "missing-rate-limits.json"))

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	server.handleHealth(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) || !strings.Contains(rec.Body.String(), `"provider_usage"`) {
		t.Fatalf("expected ok health body with usage diagnostics: %s", rec.Body.String())
	}
}

func TestAppendClaudeRateLimitCacheDockerArgsMountsExistingCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "claude-rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 42, "resets_at": 4102444800}
		}
	}`, time.Now())
	t.Setenv(claudeRateLimitsCachePathEnv, cachePath)
	t.Setenv(claudeRateLimitsCacheMaxAgeEnv, "30m")

	got := appendClaudeRateLimitCacheDockerArgs([]string{"run"})
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, cachePath+":"+containerClaudeRateLimitsCachePath+":ro") {
		t.Fatalf("expected cache volume mount in args: %#v", got)
	}
	if !strings.Contains(joined, claudeRateLimitsCachePathEnv+"="+containerClaudeRateLimitsCachePath) {
		t.Fatalf("expected container cache env in args: %#v", got)
	}
	if !strings.Contains(joined, claudeRateLimitsCacheMaxAgeEnv+"=30m") {
		t.Fatalf("expected cache max-age env in args: %#v", got)
	}
}

func TestProviderUsageStatusForCursorReturnsPlanUsage(t *testing.T) {
	billingCycleEnd := time.Now().Add(7 * 24 * time.Hour).UnixMilli()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/aiserver.v1.DashboardService/GetCurrentPeriodUsage" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"billingCycleEnd": "%d",
			"planUsage": {
				"autoPercentUsed": 26.32,
				"apiPercentUsed": 13.5,
				"totalPercentUsed": 20.25
			},
			"displayMessage": "You've used 20%% of your included usage"
		}`, billingCycleEnd)
	}))
	defer server.Close()

	bruteServer := newCursorUsageTestServer(t)
	t.Setenv("AAGENT_CURSOR_ACCESS_TOKEN", "test-cursor-token")
	t.Setenv("AAGENT_CURSOR_USAGE_URL", server.URL+"/aiserver.v1.DashboardService/GetCurrentPeriodUsage")

	usage := bruteServer.providerUsageStatus(context.Background(), config.ProviderCursor)
	if usage.Status != providerUsageStatusAvailable {
		t.Fatalf("status = %q, want %q: %+v", usage.Status, providerUsageStatusAvailable, usage)
	}
	if usage.Source != cursorUsageSource {
		t.Fatalf("source = %q, want %q", usage.Source, cursorUsageSource)
	}
	if len(usage.UsageBars) != 1 {
		t.Fatalf("usage bars length = %d, want 1: %+v", len(usage.UsageBars), usage.UsageBars)
	}
	if usage.UsageBars[0].Label != "Included usage" || usage.UsageBars[0].UsedPercent != 20 || usage.UsageBars[0].LeftPercent != 80 {
		t.Fatalf("unexpected included usage bar: %+v", usage.UsageBars[0])
	}
	if !strings.HasPrefix(usage.UsageBars[0].ResetText, "resets in ") {
		t.Fatalf("expected human-readable reset text on usage bars: %+v", usage.UsageBars)
	}
	if usage.UsageLeftText != "20% of included usage used" {
		t.Fatalf("expected usage summary %q, got %q", "20% of included usage used", usage.UsageLeftText)
	}
}

func TestProviderUsageStatusForCursorUsesTotalPercentUsedForBar(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"planUsage": {
				"limit": 7000,
				"remaining": 4192,
				"includedSpend": 2808,
				"autoPercentUsed": 2.34,
				"apiPercentUsed": 0,
				"totalPercentUsed": 2.23
			},
			"displayMessage": "You've used 40% of your included usage"
		}`))
	}))
	defer server.Close()

	bruteServer := newCursorUsageTestServer(t)
	t.Setenv("AAGENT_CURSOR_ACCESS_TOKEN", "test-cursor-token")
	t.Setenv("AAGENT_CURSOR_USAGE_URL", server.URL+"/aiserver.v1.DashboardService/GetCurrentPeriodUsage")

	usage := bruteServer.providerUsageStatus(context.Background(), config.ProviderCursor)
	if usage.Status != providerUsageStatusAvailable {
		t.Fatalf("status = %q, want %q: %+v", usage.Status, providerUsageStatusAvailable, usage)
	}
	if usage.UsageBars[0].UsedPercent != 2 || usage.UsageBars[0].LeftPercent != 98 {
		t.Fatalf("unexpected total usage bar: %+v", usage.UsageBars[0])
	}
	if usage.UsageLeftText != "2% of included usage used" {
		t.Fatalf("usage summary = %q, want totalPercentUsed summary", usage.UsageLeftText)
	}
}

func TestProviderUsageStatusForCursorReturnsUnavailableWithoutToken(t *testing.T) {
	bruteServer := newCursorUsageTestServer(t)
	t.Setenv("AAGENT_CURSOR_ACCESS_TOKEN", "")
	t.Setenv("AAGENT_CURSOR_SKIP_PLATFORM_AUTH", "true")

	usage := bruteServer.providerUsageStatus(context.Background(), config.ProviderCursor)
	if usage.Status != providerUsageStatusUnavailable {
		t.Fatalf("status = %q, want %q", usage.Status, providerUsageStatusUnavailable)
	}
	if !strings.Contains(usage.UsageLeftText, "access token not found") {
		t.Fatalf("expected missing-token explanation, got %q", usage.UsageLeftText)
	}
}

func newCursorUsageTestServer(t *testing.T) *Server {
	t.Helper()
	agentPath := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(agentPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AAGENT_CURSOR_CLI_PATH", agentPath)
	return &Server{config: config.DefaultConfig()}
}

func newAnthropicUsageTestServer(t *testing.T) *Server {
	t.Helper()
	claudePath := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(claudePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AAGENT_CLAUDE_CLI_PATH", claudePath)
	return &Server{config: config.DefaultConfig()}
}

func writeAnthropicRateLimitCache(t *testing.T, path, body string, modTime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func codexTestJWT(t *testing.T, accountID string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	claims, err := json.Marshal(map[string]interface{}{
		"https://api.openai.com/auth": map[string]interface{}{
			"chatgpt_account_id": accountID,
		},
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(claims)
	return header + "." + payload + ".signature"
}

func TestProviderUsageBelowMinBalance(t *testing.T) {
	now := time.Now()
	usage := ProviderUsageResponse{Status: providerUsageStatusAvailable, UsageBars: []ProviderUsageBar{
		{Label: "5h", LeftPercent: 2},
		{Label: "weekly", LeftPercent: 8, LongTerm: true},
	}}
	if blocked, _ := providerUsageBelowMinBalance(usage, 10, now); !blocked {
		t.Fatal("expected weekly bar below 10% to block")
	}
	if blocked, _ := providerUsageBelowMinBalance(usage, 0, now); blocked {
		t.Fatal("0 must disable the limit")
	}
	if blocked, _ := providerUsageBelowMinBalance(usage, 5, now); blocked {
		t.Fatal("8% left must not block at 5% minimum")
	}
}

func TestProviderUsageStatusReportsEffectiveMinBalance(t *testing.T) {
	server := newAnthropicUsageTestServer(t)
	cachePath := filepath.Join(t.TempDir(), "rate-limits.json")
	writeAnthropicRateLimitCache(t, cachePath, `{
		"rate_limits": {
			"five_hour": {"used_percentage": 37, "resets_at": 4102444800},
			"seven_day": {"used_percentage": 12, "resets_at": 4103049600}
		}
	}`, time.Now())
	t.Setenv(claudeRateLimitsCachePathEnv, cachePath)

	reserve := 25
	server.config.Providers[string(config.ProviderAnthropic)] = config.Provider{MinBalancePercent: &reserve}

	if got := server.providerUsageStatus(context.Background(), config.ProviderAnthropic).MinBalancePercent; got != reserve {
		t.Fatalf("min_balance_percent = %d, want %d", got, reserve)
	}
	// Unset config falls back to the default reserve so clients always have a stop line.
	delete(server.config.Providers, string(config.ProviderAnthropic))
	if got := server.providerUsageStatus(context.Background(), config.ProviderAnthropic).MinBalancePercent; got != config.DefaultMinBalancePercent {
		t.Fatalf("default min_balance_percent = %d, want %d", got, config.DefaultMinBalancePercent)
	}
}
