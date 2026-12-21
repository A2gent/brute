package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/lmstudio"
)

func TestOMLXProviderDefinitionAndClient(t *testing.T) {
	def := config.GetProviderDefinition(config.ProviderOMLX)
	if def == nil {
		t.Fatal("expected ProviderOMLX definition")
	}
	if def.DisplayName != "oMLX" || def.DefaultURL != "http://localhost:8000/v1" || def.RequiresKey {
		t.Fatalf("unexpected oMLX definition: %+v", def)
	}

	cfg := config.DefaultConfig()
	cfg.DefaultModel = "claude-opus-5-5"
	cfg.Providers[string(config.ProviderOMLX)] = config.Provider{
		Name:    string(config.ProviderOMLX),
		BaseURL: "http://127.0.0.1:8670/admin/dashboard",
		APIKey:  "sk-omlx-test",
	}
	srv := &Server{config: cfg}

	if got := srv.resolveCreateSessionModel(string(config.ProviderOMLX), ""); got != "" {
		t.Fatalf("resolveCreateSessionModel(omlx, empty) = %q, want empty", got)
	}

	client, err := srv.createBaseLLMClient(config.ProviderOMLX, "mlx-model")
	if err != nil {
		t.Fatalf("createBaseLLMClient(omlx) error = %v", err)
	}
	lmsClient, ok := client.(*lmstudio.Client)
	if !ok {
		t.Fatalf("expected *lmstudio.Client, got %T", client)
	}
	if lmsClient.ErrorLabel != "oMLX" {
		t.Fatalf("ErrorLabel = %q, want oMLX", lmsClient.ErrorLabel)
	}
}

func TestHandleListOMLXModelsAndContextWindow(t *testing.T) {
	omlxServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-omlx-secret" {
			t.Errorf("unexpected auth header %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"object":"list","data":[
			{"id":"z-model","max_model_len":65536},
			{"id":"a-model","max_model_len":131072}
		]}`))
	}))
	defer omlxServer.Close()

	cfg := config.DefaultConfig()
	cfg.Providers[string(config.ProviderOMLX)] = config.Provider{
		Name:    string(config.ProviderOMLX),
		BaseURL: omlxServer.URL + "/admin/dashboard",
		APIKey:  "sk-omlx-secret",
	}
	srv := &Server{config: cfg}

	req := httptest.NewRequest(http.MethodGet, "/providers/omlx/models?base_url="+omlxServer.URL+"/admin/dashboard", nil)
	rec := httptest.NewRecorder()
	srv.handleListOMLXModels(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp ListProviderModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Models) != 2 || resp.Models[0] != "a-model" || resp.Models[1] != "z-model" {
		t.Fatalf("unexpected models: %v", resp.Models)
	}

	if got := config.ResolveContextWindow(config.ProviderOMLX, cfg.Providers[string(config.ProviderOMLX)], "a-model"); got != 131072 {
		t.Fatalf("ResolveContextWindow = %d, want 131072", got)
	}
}
