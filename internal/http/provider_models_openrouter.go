package http

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
)

const (
	openRouterModelsURL            = "https://openrouter.ai/api/v1/models"
	openRouterModelsRequestTimeout = 10 * time.Second
)

var (
	openRouterEffortOrder          = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	openRouterDefaultEffortLevels  = []string{"none", "low", "medium", "high", "xhigh", "max"}
)

type openRouterModelsHTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type openRouterCatalogEntry struct {
	ID               string
	Name             string
	SupportedVoices  []string
	ReasoningEfforts []string
	Endpoints        []string
}

type openRouterModelsResponse struct {
	Data []struct {
		ID                  string   `json:"id"`
		Name                string   `json:"name"`
		ContextLength       int      `json:"context_length"`
		SupportedVoices     []string `json:"supported_voices"`
		SupportedParameters []string `json:"supported_parameters"`
		Endpoints           []string `json:"endpoints"`
		Reasoning           *struct {
			SupportedEfforts []string `json:"supported_efforts"`
		} `json:"reasoning"`
	} `json:"data"`
}

// refreshOpenRouterContextWindows populates the model context cache at startup,
// so context resolution does not depend on the user opening the model picker.
func (s *Server) refreshOpenRouterContextWindows(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := fetchOpenRouterCatalog(ctx, s.openRouterModelsClient, "", ""); err != nil {
		logging.Warn("Failed to refresh OpenRouter model context windows: %v", err)
	}
}

func (s *Server) handleListOpenRouterModels(w http.ResponseWriter, r *http.Request) {
	provider := s.config.Providers[string(config.ProviderOpenRouter)]
	apiKey := strings.TrimSpace(provider.APIKey)
	if apiKey == "" {
		apiKey = s.apiKeyFromEnv(config.ProviderOpenRouter)
	}
	if apiKey == "" {
		s.errorResponse(w, http.StatusBadRequest, "OpenRouter API key is not configured")
		return
	}

	catalog, err := fetchOpenRouterCatalog(r.Context(), s.openRouterModelsClient, apiKey, "")
	if err != nil {
		s.errorResponse(w, http.StatusBadGateway, "Failed to fetch models from OpenRouter: "+err.Error())
		return
	}
	models := make([]string, 0, len(catalog))
	reasoningEfforts := make(map[string][]string)
	for _, model := range catalog {
		models = append(models, model.ID)
		if len(model.ReasoningEfforts) > 0 {
			reasoningEfforts[model.ID] = model.ReasoningEfforts
		}
	}
	resp := ListProviderModelsResponse{Models: models}
	if len(reasoningEfforts) > 0 {
		resp.ReasoningEfforts = reasoningEfforts
	}
	s.jsonResponse(w, http.StatusOK, resp)
}

func normalizeOpenRouterReasoningEfforts(supportedEfforts, supportedParams []string) []string {
	if len(supportedEfforts) > 0 {
		seen := make(map[string]struct{}, len(supportedEfforts))
		for _, raw := range supportedEfforts {
			level := strings.ToLower(strings.TrimSpace(raw))
			if level != "" {
				seen[level] = struct{}{}
			}
		}
		ordered := make([]string, 0, len(seen))
		for _, level := range openRouterEffortOrder {
			if _, ok := seen[level]; ok {
				ordered = append(ordered, level)
			}
		}
		if len(ordered) > 0 {
			return ordered
		}
	}
	if slices.Contains(supportedParams, "reasoning_effort") {
		return append([]string(nil), openRouterDefaultEffortLevels...)
	}
	return nil
}

func fetchOpenRouterCatalog(ctx context.Context, client openRouterModelsHTTPClient, apiKey, outputModalities string) ([]openRouterCatalogEntry, error) {
	if client == nil {
		client = http.DefaultClient
	}
	requestCtx, cancel := context.WithTimeout(ctx, openRouterModelsRequestTimeout)
	defer cancel()

	catalogURL := openRouterModelsURL
	if modality := strings.TrimSpace(outputModalities); modality != "" {
		catalogURL = openRouterModelsURL + "?output_modalities=" + url.QueryEscape(modality)
	}

	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, catalogURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to OpenRouter: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read OpenRouter models response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OpenRouter returned error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload openRouterModelsResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("failed to parse OpenRouter models response: %w", err)
	}

	models := make([]openRouterCatalogEntry, 0, len(payload.Data))
	contextCache := make(map[string]int, len(payload.Data))
	for _, model := range payload.Data {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			continue
		}
		var supportedEfforts []string
		if model.Reasoning != nil {
			supportedEfforts = model.Reasoning.SupportedEfforts
		}
		models = append(models, openRouterCatalogEntry{
			ID:               id,
			Name:             strings.TrimSpace(model.Name),
			SupportedVoices:  model.SupportedVoices,
			ReasoningEfforts: normalizeOpenRouterReasoningEfforts(supportedEfforts, model.SupportedParameters),
			Endpoints:        model.Endpoints,
		})
		if model.ContextLength > 0 {
			contextCache[id] = model.ContextLength
		}
	}
	config.CacheOpenRouterModelContextWindows(contextCache)
	sort.SliceStable(models, func(i, j int) bool {
		return models[i].ID < models[j].ID
	})
	return models, nil
}
