package http

import (
	"net/http"
	"slices"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/jev"
)

const (
	systemOneOpenRouterBaseURL      = "https://openrouter.ai/api/v1"
	systemOneOpenRouterDefaultModel = "perplexity/pplx-decider-v1.3:free"
	openRouterDecisionsModality     = "decisions"
	openRouterDecisionsEndpoint     = "/api/alpha/decisions"
)

// OpenRouter's /systemone speaks the TypeSafe contract, so the Jev client is reused as is.
// The model must always be explicit: the provider's own model is a chat model and the Jev
// client's pinned default does not exist on OpenRouter.
func (s *Server) openRouterSystemOneClient(model string) (client *jev.Client, egressKey string) {
	apiKey := s.resolveOpenRouterAPIKey()
	if apiKey == "" {
		return nil, ""
	}
	if model == "" {
		model = systemOneOpenRouterDefaultModel
	}
	baseURL := systemOneOpenRouterBaseURL
	if s.config != nil {
		if override := normalizeOpenAIBaseURL(s.config.Providers[string(config.ProviderOpenRouter)].BaseURL); override != "" {
			baseURL = override
		}
	}
	return jev.NewClient(apiKey, model, baseURL), apiKey
}

func (s *Server) handleListOpenRouterDecisionModels(w http.ResponseWriter, r *http.Request) {
	apiKey := s.resolveOpenRouterAPIKey()
	if apiKey == "" {
		s.errorResponse(w, http.StatusBadRequest, "OpenRouter API key is not configured")
		return
	}
	catalog, err := fetchOpenRouterCatalog(r.Context(), s.openRouterModelsClient, apiKey, openRouterDecisionsModality)
	if err != nil {
		s.errorResponse(w, http.StatusBadGateway, "Failed to fetch decision models from OpenRouter: "+err.Error())
		return
	}
	models := make([]string, 0, len(catalog))
	for _, model := range catalog {
		// WHY: the decisions modality also lists extraction-only models, which cannot answer
		// System One questions. Entries without endpoint data are kept rather than hidden.
		if len(model.Endpoints) == 0 || slices.Contains(model.Endpoints, openRouterDecisionsEndpoint) {
			models = append(models, model.ID)
		}
	}
	s.jsonResponse(w, http.StatusOK, ListProviderModelsResponse{Models: models})
}
