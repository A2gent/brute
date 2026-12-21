// handlers_settings.go keeps settings endpoints isolated from the former monolithic server.go.
package http

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/filesearch"
	"github.com/A2gent/brute/internal/runtimeenv"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

const agentNameSettingKey = "AAGENT_NAME"

const sessionsFolderSettingKey = "AAGENT_SESSIONS_FOLDER"

const defaultAgentName = "A2gent"

func isBranchTaskDocAppSettingKey(key string) bool {
	trimmedKey := strings.TrimSpace(key)
	return trimmedKey == projectBranchTaskDocDirectorySettingKey ||
		trimmedKey == projectBranchTaskDocModeSettingKey ||
		strings.HasPrefix(trimmedKey, legacyBranchTaskDocDirectorySettingPrefix) ||
		strings.HasPrefix(trimmedKey, legacyBranchTaskDocModeSettingPrefix)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.store.GetSettings()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to load settings: "+err.Error())
		return
	}
	customEnv, err := loadCustomEnv(s.store)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to load custom env: "+err.Error())
		return
	}
	response := s.settingsResponseWithJev(settings, customEnv)
	response.EffectiveProviderTransitionMode = s.transitionMode()
	s.jsonResponse(w, http.StatusOK, response)
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req UpdateSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	if req.Settings == nil {
		req.Settings = map[string]string{}
	}

	if mode, ok := req.Settings[providerTransitionModeSetting]; ok {
		if _, err := session.TransitionMode(mode); err != nil {
			s.errorResponse(w, 400, err.Error())
			return
		}
	}

	maxSteps := 0
	if raw, ok := req.Settings[maxStepsSettingKey]; ok {
		parsed, err := parseMaxStepsSetting(raw)
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, err.Error())
			return
		}
		maxSteps = parsed
		delete(req.Settings, maxStepsSettingKey)
	}

	if raw, ok := req.Settings[maxOpenSuggestionsSettingKey]; ok {
		parsed, err := parseMaxOpenSuggestionsSetting(raw)
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, err.Error())
			return
		}
		req.Settings[maxOpenSuggestionsSettingKey] = strconv.Itoa(parsed)
	}

	previousSettings, err := s.store.GetSettings()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to load existing settings: "+err.Error())
		return
	}

	oldCustomEnv, err := loadCustomEnv(s.store)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to load existing custom env: "+err.Error())
		return
	}

	// Single-setting editors must not round-trip a filtered GET response as a
	// replacement: hidden settings and custom environment values would be lost.
	if req.Merge {
		for key, value := range previousSettings {
			if _, supplied := req.Settings[key]; !supplied {
				req.Settings[key] = value
			}
		}
	}

	if _, supplied := req.Settings[concurrencySettingKey]; !supplied && previousSettings[concurrencySettingKey] != "" {
		req.Settings[concurrencySettingKey] = previousSettings[concurrencySettingKey]
	}

	nextCustomEnv := map[string]string{}
	if req.CustomEnv != nil {
		nextCustomEnv = *req.CustomEnv
	} else if req.Merge {
		nextCustomEnv = oldCustomEnv
	}

	if err := s.saveSettingsWithSessionSummaryPrompt(req.Settings, nextCustomEnv); err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to save settings: "+err.Error())
		return
	}

	if maxSteps > 0 {
		if err := s.saveMaxSteps(maxSteps); err != nil {
			s.errorResponse(w, http.StatusInternalServerError, "Failed to save max steps: "+err.Error())
			return
		}
	}

	syncCustomEnvToEnv(oldCustomEnv, nextCustomEnv)
	if previousSettings[concurrencySettingKey] != req.Settings[concurrencySettingKey] {
		s.invalidateConcurrencyConfig()
		s.scheduleSessionQueueResume()
	}
	syncSpeechSettings(previousSettings, req.Settings)
	filesearch.SetIndexingEnabledFromSettings(req.Settings)
	folder := strings.TrimSpace(req.Settings[sessionsFolderSettingKey])
	if folder == "" {
		folder = filepath.Join(s.config.DataPath, "sessions")
	}
	s.sessionManager.SetJSONLFolder(folder)
	go s.applyDataRetention() // apply new limits right away
	response := s.settingsResponseWithJev(req.Settings, nextCustomEnv)
	response.EffectiveProviderTransitionMode = s.transitionMode()
	s.jsonResponse(w, http.StatusOK, response)
}

func settingsResponse(settings map[string]string, customEnv map[string]string) SettingsResponse {
	out := make(map[string]string, len(settings)+1)
	for key, value := range settings {
		if isBranchTaskDocAppSettingKey(key) || strings.TrimSpace(key) == gitCommitProviderSettingKey {
			continue
		}
		out[key] = value
	}
	for _, key := range []string{jevAdmissionSettingKey, jevToolsetsSettingKey} {
		if strings.TrimSpace(out[key]) == "" {
			out[key] = "true"
		}
	}
	if strings.TrimSpace(out[toolResultCompressionSettingKey]) == "" {
		// WHY: The UI should render the effective runtime default, not a missing key,
		// so new installs and existing users both see compression enabled by default.
		out[toolResultCompressionSettingKey] = "true"
	}
	if strings.TrimSpace(out[sessionsRetentionMaxMBSettingKey]) == "" {
		out[sessionsRetentionMaxMBSettingKey] = strconv.Itoa(defaultSessionsRetentionMaxMB)
	}
	if strings.TrimSpace(out[dataRetentionDaysSettingKey]) == "" {
		out[dataRetentionDaysSettingKey] = strconv.Itoa(defaultDataRetentionDays)
	}
	if strings.TrimSpace(out[maxOpenSuggestionsSettingKey]) == "" {
		out[maxOpenSuggestionsSettingKey] = strconv.Itoa(tools.DefaultMaxOpenSuggestionsPerSession)
	}
	if strings.TrimSpace(out[filesearch.IndexingEnabledSettingKey]) == "" {
		out[filesearch.IndexingEnabledSettingKey] = "false"
	}
	if strings.TrimSpace(out[storage.BrowserChromeHeadlessSettingKey]) == "" {
		out[storage.BrowserChromeHeadlessSettingKey] = "true"
	}
	return SettingsResponse{
		Settings:                               out,
		CustomEnv:                              compactSettingsMap(customEnv),
		DefaultSystemPrompt:                    agent.DefaultSystemPrompt(),
		DefaultSystemPromptWithoutBuiltInTools: agent.DefaultSystemPromptWithoutBuiltInTools(),
		DefaultPromptTemplates:                 defaultPromptTemplateSettings(),
	}
}

func (s *Server) handleEstimateInstructionPrompt(w http.ResponseWriter, r *http.Request) {
	var req UpdateSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	settings := req.Settings
	if settings == nil {
		loaded, err := s.store.GetSettings()
		if err != nil {
			s.errorResponse(w, http.StatusInternalServerError, "Failed to load settings: "+err.Error())
			return
		}
		settings = loaded
	}

	snapshot := s.composeSystemPromptSnapshotWithSettings(nil, settings)
	if snapshot == nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to compose instruction snapshot")
		return
	}

	blocks := make([]SystemPromptBlockSnapshotPayload, len(snapshot.Blocks))
	for i, block := range snapshot.Blocks {
		blocks[i] = SystemPromptBlockSnapshotPayload{
			Type:            block.Type,
			Value:           block.Value,
			Enabled:         block.Enabled,
			ResolvedContent: block.ResolvedContent,
			SourcePath:      block.SourcePath,
			Error:           block.Error,
			EstimatedTokens: block.EstimatedTokens,
		}
	}

	s.jsonResponse(w, http.StatusOK, map[string]interface{}{
		"snapshot": SystemPromptSnapshotPayload{
			BasePrompt:        snapshot.BasePrompt,
			CombinedPrompt:    snapshot.CombinedPrompt,
			BaseEstimated:     snapshot.BaseEstimated,
			CombinedEstimated: snapshot.CombinedEstimated,
			ToolsEstimated:    newPromptToolSet(s.resolveEnabledToolDefinitions(settings), false).schemaTokens,
			Blocks:            blocks,
		},
	})
}

func loadCustomEnv(store storage.Store) (map[string]string, error) {
	customStore, ok := store.(storage.CustomEnvStore)
	if !ok {
		return map[string]string{}, nil
	}
	env, err := customStore.GetCustomEnv()
	if err != nil {
		return nil, err
	}
	return compactSettingsMap(env), nil
}

func compactSettingsMap(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for key, value := range values {
		k := strings.TrimSpace(key)
		if k == "" {
			continue
		}
		out[k] = value
	}
	return out
}

func syncCustomEnvToEnv(previous map[string]string, next map[string]string) {
	runtimeenv.SyncCustomEnv(compactSettingsMap(previous), compactSettingsMap(next))
}

func syncSettingsToEnv(previous map[string]string, next map[string]string) {
	// Compatibility shim for older tests/callers. App settings no longer sync to
	// process env; only explicitly separated custom env does.
	syncCustomEnvToEnv(previous, next)
}
