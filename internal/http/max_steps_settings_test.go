package http

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/config"
)

func maxStepsSettingsCall(t *testing.T, s *Server, method, body string) (int, map[string]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest(method, "/settings", strings.NewReader(body)))
	var result struct {
		Settings map[string]string `json:"settings"`
	}
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, result.Settings
}

func TestMaxStepsSettingRoundTripPersistsToConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("AAGENT_CONFIG_PATH", configPath)
	cfg := config.DefaultConfig()
	cfg.MaxSteps = 50
	s := newProviderTestServer(t, cfg)

	code, settings := maxStepsSettingsCall(t, s, "GET", "")
	if code != 200 || settings[maxStepsSettingKey] != "50" {
		t.Fatalf("GET = %d %v", code, settings)
	}

	code, settings = maxStepsSettingsCall(t, s, "PUT", `{"merge":true,"settings":{"AAGENT_MAX_STEPS":" 175 "}}`)
	if code != 200 || settings[maxStepsSettingKey] != "175" {
		t.Fatalf("PUT = %d %v", code, settings)
	}
	if cfg.MaxSteps != 175 {
		t.Fatalf("running config MaxSteps = %d, want 175", cfg.MaxSteps)
	}
	stored, err := s.store.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := stored[maxStepsSettingKey]; ok {
		t.Fatalf("max steps must live in config.json only, got app settings %v", stored)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("config not persisted: %v", err)
	}
	var saved struct {
		MaxSteps int `json:"max_steps"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.MaxSteps != 175 {
		t.Fatalf("persisted max_steps = %d, want 175", saved.MaxSteps)
	}

	code, settings = maxStepsSettingsCall(t, s, "PUT", `{"merge":true,"settings":{"AAGENT_NAME":"other"}}`)
	if code != 200 || settings[maxStepsSettingKey] != "175" || cfg.MaxSteps != 175 {
		t.Fatalf("unrelated update changed max steps: %d %v", code, settings)
	}
}

func TestMaxStepsSettingRejectsInvalidValues(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("AAGENT_CONFIG_PATH", configPath)
	cfg := config.DefaultConfig()
	cfg.MaxSteps = 50
	s := newProviderTestServer(t, cfg)

	for _, value := range []string{"0", "-3", "abc", "", "1.5"} {
		code, _ := maxStepsSettingsCall(t, s, "PUT", `{"merge":true,"settings":{"AAGENT_MAX_STEPS":"`+value+`"}}`)
		if code != 400 {
			t.Fatalf("value %q: status = %d, want 400", value, code)
		}
	}
	if cfg.MaxSteps != 50 {
		t.Fatalf("MaxSteps = %d, want unchanged 50", cfg.MaxSteps)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("config must not be written on invalid input: %v", err)
	}
}

func TestEffectiveMaxStepsFallsBackToDefault(t *testing.T) {
	if got := (&Server{config: &config.Config{}}).effectiveMaxSteps(); got != defaultMaxSteps {
		t.Fatalf("effectiveMaxSteps = %d, want %d", got, defaultMaxSteps)
	}
}
