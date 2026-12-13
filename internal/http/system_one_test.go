package http

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/jev"
)

func TestSystemOneLMStudioBackendWorksWithoutJevKey(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	var gotModel string
	lmstudio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel = body.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": `{"ok": {"yes": 0.8, "no": 0.2}}`}}},
		})
	}))
	defer lmstudio.Close()
	t.Setenv("LM_STUDIO_BASE_URL", lmstudio.URL+"/v1")

	server, store := newClassifyRegistrationTestServer(t, config.Provider{}, nil)
	if client, _ := server.systemOneClient(); client != nil {
		t.Fatal("default Jev backend without a key must stay unconfigured")
	}
	if err := store.SaveSettings(map[string]string{systemOneBackendSettingKey: "lmstudio", systemOneModelSettingKey: "local/model"}); err != nil {
		t.Fatal(err)
	}
	client, egressKey := server.systemOneClient()
	if client == nil || egressKey != "" {
		t.Fatalf("lmstudio backend not selected: client=%v key=%q", client, egressKey)
	}
	resp, err := client.SystemOne(context.Background(), jev.SystemOneRequest{
		State: "hi", Questions: map[string]jev.Question{"ok": {Type: "noul", Instructions: "greeting?"}},
	})
	if err != nil || resp.Answers["ok"].Noul == nil || *resp.Answers["ok"].Noul != 0.8 || gotModel != "local/model" {
		t.Fatalf("SystemOne via LM Studio: resp=%+v err=%v model=%q", resp, err, gotModel)
	}
	if server.relevanceGate() == nil {
		t.Fatal("automation must use the local backend")
	}
}

func TestSystemOneProbeUsesUnsavedSelectionAndReportsTiming(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	lmstudio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": `{"answer": {"0": 0.1, "1": 0.2, "2": 0.7}}`}}},
		})
	}))
	defer lmstudio.Close()
	t.Setenv("LM_STUDIO_BASE_URL", lmstudio.URL+"/v1")
	server, _ := newClassifyRegistrationTestServer(t, config.Provider{}, nil)

	rec := httptest.NewRecorder()
	server.handleTestSystemOne(rec, httptest.NewRequest(http.MethodPost, "/system-one/test", strings.NewReader(
		`{"backend":"lmstudio","model":"local/model","text":"hello","question":"how urgent?","type":"score","criteria":{"0":"low","1":"mid","2":"high"}}`)))
	var out systemOneProbeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("probe: %d %s", rec.Code, rec.Body.String())
	}
	if out.Error != "" || out.Answer == nil || out.Answer.Score == nil || *out.Answer.Score < 1.59 || *out.Answer.Score > 1.61 || out.Model != "local/model" {
		t.Fatalf("probe response = %+v", out)
	}

	rec = httptest.NewRecorder()
	server.handleTestSystemOne(rec, httptest.NewRequest(http.MethodPost, "/system-one/test", strings.NewReader(`{"backend":"jev","text":"x","question":"?","type":"noul"}`)))
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Error == "" {
		t.Fatalf("missing Jev key must be reported, got %s", rec.Body.String())
	}
}

func TestSystemOneOpenRouterBackendUsesProviderKeyAndDecisionModel(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	var gotPath, gotAuth, gotModel string
	openRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotPath, gotAuth, gotModel = r.URL.Path, r.Header.Get("Authorization"), body.Model
		_, _ = io.WriteString(w, `{"model":"perplexity/pplx-decider-v1.3-20261112","provider":"Perplexity","answers":{"ok":{"type":"noul","noul":0.9}},"usage":{"input_tokens":3,"output_tokens":1,"cost":0}}`)
	}))
	defer openRouter.Close()

	server, store := newClassifyRegistrationTestServer(t, config.Provider{}, nil)
	if err := store.SaveSettings(map[string]string{systemOneBackendSettingKey: " OpenRouter "}); err != nil {
		t.Fatal(err)
	}
	if backend, _ := server.systemOneSelection(); backend != systemOneBackendOpenRouter {
		t.Fatalf("backend = %q, want openrouter", backend)
	}
	if client, key := server.systemOneClient(); client != nil || key != "" {
		t.Fatalf("openrouter backend without a key must stay unconfigured: client=%v key=%q", client, key)
	}

	server.config.Providers[string(config.ProviderOpenRouter)] = config.Provider{APIKey: " or-key ", Model: "chat/model", BaseURL: openRouter.URL + "/api/v1/"}
	client, egressKey := server.systemOneClient()
	if client == nil || egressKey != "or-key" {
		t.Fatalf("openrouter backend not selected: client=%v key=%q", client, egressKey)
	}
	resp, err := client.SystemOne(context.Background(), jev.SystemOneRequest{
		State: "hi", Questions: map[string]jev.Question{"ok": {Type: "noul", Instructions: "greeting?"}},
	})
	if err != nil || resp.Answers["ok"].Noul == nil || *resp.Answers["ok"].Noul != 0.9 {
		t.Fatalf("SystemOne via OpenRouter: resp=%+v err=%v", resp, err)
	}
	if gotPath != "/api/v1/systemone" || gotAuth != "Bearer or-key" || gotModel != systemOneOpenRouterDefaultModel {
		t.Fatalf("request path=%q auth=%q model=%q", gotPath, gotAuth, gotModel)
	}

	rec := httptest.NewRecorder()
	server.handleTestSystemOne(rec, httptest.NewRequest(http.MethodPost, "/system-one/test", strings.NewReader(
		`{"backend":"openrouter","model":"typesafe/jev-1.13","text":"hi","question":"greeting?","type":"noul"}`)))
	var out systemOneProbeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Error != "" || out.Backend != systemOneBackendOpenRouter || gotModel != "typesafe/jev-1.13" {
		t.Fatalf("probe: %s (sent model %q)", rec.Body.String(), gotModel)
	}
}

func TestSystemOneBackendNormalization(t *testing.T) {
	for raw, want := range map[string]string{"": "jev", "unknown": "jev", "JEV": "jev", " LMStudio": "lmstudio", "OpenRouter ": "openrouter"} {
		if got := normalizeSystemOneBackend(raw); got != want {
			t.Errorf("normalizeSystemOneBackend(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSystemOneProbeReportsMissingOpenRouterKey(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "")
	server, _ := newClassifyRegistrationTestServer(t, config.Provider{}, nil)
	rec := httptest.NewRecorder()
	server.handleTestSystemOne(rec, httptest.NewRequest(http.MethodPost, "/system-one/test", strings.NewReader(`{"backend":"OpenRouter","text":"x","question":"?","type":"noul"}`)))
	var out systemOneProbeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Backend != systemOneBackendOpenRouter || !strings.Contains(out.Error, "OpenRouter API key") {
		t.Fatalf("missing OpenRouter key must be reported, got %s", rec.Body.String())
	}
}

func TestOpenRouterDecisionModelsListsOnlyDecisionEndpoints(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "")
	client := openRouterModelsDoFunc(func(req *http.Request) (*http.Response, error) {
		if got := req.URL.String(); got != "https://openrouter.ai/api/v1/models?output_modalities=decisions" {
			t.Fatalf("catalog URL = %q", got)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`{"data":[
			{"id":"typesafe/jev-1.13","endpoints":["/api/alpha/decisions"]},
			{"id":"perplexity/pplx-decider-v1.3:free","endpoints":["/api/alpha/decisions","/api/alpha/extractions"]},
			{"id":"cloudflare/clairic","endpoints":["/api/alpha/extractions"]},
			{"id":"legacy/decider"}]}`))}, nil
	})
	cfg := config.DefaultConfig()
	server := &Server{config: cfg, openRouterModelsClient: client}

	rec := httptest.NewRecorder()
	server.handleListOpenRouterDecisionModels(rec, httptest.NewRequest(http.MethodGet, "/providers/openrouter/decision-models", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing key status = %d", rec.Code)
	}

	cfg.Providers[string(config.ProviderOpenRouter)] = config.Provider{APIKey: "or-key"}
	rec = httptest.NewRecorder()
	server.handleListOpenRouterDecisionModels(rec, httptest.NewRequest(http.MethodGet, "/providers/openrouter/decision-models", nil))
	var response ListProviderModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("decision models: %d %s", rec.Code, rec.Body.String())
	}
	if got := strings.Join(response.Models, ","); got != "legacy/decider,perplexity/pplx-decider-v1.3:free,typesafe/jev-1.13" {
		t.Fatalf("decision models = %q", got)
	}
}
