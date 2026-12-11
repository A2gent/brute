package http

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/A2gent/brute/internal/speechengine"
	"github.com/A2gent/brute/internal/tools"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/A2gent/brute/internal/tools/integrationtools"
)

type speechModel struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Engine    string   `json:"engine,omitempty"`
	Voice     string   `json:"voice,omitempty"`
	Languages []string `json:"languages,omitempty"`
	Quality   string   `json:"quality,omitempty"`
	Available bool     `json:"available"`
	Source    string   `json:"source,omitempty"`
}

type speechModelsResponse struct {
	Models []speechModel `json:"models"`
}

var recommendedSpeechModels = []speechModel{
	{ID: "kokoro", Label: "Kokoro v1.0", Engine: "kokoro_tts", Quality: "high", Languages: []string{"en", "es", "fr", "hi", "it", "ja", "pt", "zh"}},
	{ID: "qwen3_tts", Label: "Qwen3 TTS", Engine: "qwen3_tts", Quality: "high", Languages: []string{"en", "ru", "zh", "ja", "ko", "de", "fr", "es", "it", "pt"}},
	{ID: "silero_tts", Label: "Silero TTS (Russian)", Engine: "silero_tts", Quality: "high", Languages: []string{"ru"}},
	{ID: "phonon_tts", Label: "Phonon 31M", Engine: "phonon_tts", Quality: "high", Languages: []string{"en"}},
	{ID: "kitten_tts", Label: "Kitten TTS 2 Mini", Engine: "kitten_tts", Quality: "high", Languages: []string{"en", "de", "es", "it", "pt", "ru", "hi", "da", "fi", "fr", "ko", "nl", "sv", "sw", "tr"}},
	{ID: "voxcpm2_tts", Label: "VoxCPM2", Engine: "voxcpm2_tts", Quality: "high", Languages: []string{"en", "ru", "zh", "ja", "ko", "de", "fr", "es", "it", "pt"}},
	{ID: "auto", Label: "Auto (local only)", Languages: []string{"en", "ru"}, Quality: "auto", Available: true},
	{ID: "edge_tts:en-US-EmmaMultilingualNeural", Label: "Edge Emma multilingual", Engine: "edge_tts", Voice: "en-US-EmmaMultilingualNeural", Languages: []string{"en", "ru"}, Quality: "high"},
	{ID: "edge_tts:en-US-AndrewMultilingualNeural", Label: "Edge Andrew multilingual", Engine: "edge_tts", Voice: "en-US-AndrewMultilingualNeural", Languages: []string{"en", "ru"}, Quality: "high"},
	{ID: "edge_tts:en-US-AvaMultilingualNeural", Label: "Edge Ava multilingual", Engine: "edge_tts", Voice: "en-US-AvaMultilingualNeural", Languages: []string{"en", "ru"}, Quality: "high"},
	{ID: "edge_tts:ru-RU-DmitryNeural", Label: "Edge Dmitry (Russian)", Engine: "edge_tts", Voice: "ru-RU-DmitryNeural", Languages: []string{"ru"}, Quality: "medium"},
	{ID: "edge_tts:ru-RU-SvetlanaNeural", Label: "Edge Svetlana (Russian)", Engine: "edge_tts", Voice: "ru-RU-SvetlanaNeural", Languages: []string{"ru"}, Quality: "medium"},
	{ID: "piper_tts:en_US-ryan-high", Label: "Piper Ryan (English high)", Engine: "piper_tts", Voice: "en_US-ryan-high", Languages: []string{"en"}, Quality: "high"},
	{ID: "piper_tts:en_US-lessac-medium", Label: "Piper Lessac (English)", Engine: "piper_tts", Voice: "en_US-lessac-medium", Languages: []string{"en"}, Quality: "medium"},
	{ID: "piper_tts:ru_RU-ruslan-medium", Label: "Piper Ruslan (Russian)", Engine: "piper_tts", Voice: "ru_RU-ruslan-medium", Languages: []string{"ru"}, Quality: "medium"},
	{ID: "macos_say_tts:Samantha", Label: "macOS Samantha (English)", Engine: "macos_say_tts", Voice: "Samantha", Languages: []string{"en"}, Quality: "low"},
	{ID: "macos_say_tts:Milena", Label: "macOS Milena (Russian)", Engine: "macos_say_tts", Voice: "Milena", Languages: []string{"ru"}, Quality: "low"},
	{ID: "elevenlabs_tts:eleven_multilingual_v2", Label: "ElevenLabs multilingual v2", Engine: "elevenlabs_tts", Voice: "eleven_multilingual_v2", Languages: []string{"en", "ru"}, Quality: "high"},
	{ID: "elevenlabs_tts:eleven_turbo_v2_5", Label: "ElevenLabs turbo v2.5", Engine: "elevenlabs_tts", Voice: "eleven_turbo_v2_5", Languages: []string{"en", "ru"}, Quality: "high"},
}

var managedLocalSpeechEngines = map[string]bool{
	"kokoro_tts": true, "qwen3_tts": true, "silero_tts": true,
	"phonon_tts": true, "kitten_tts": true, "voxcpm2_tts": true,
}

func parseSpeechModel(id string) (string, string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return "", "", nil
	}
	switch trimmed {
	case "kokoro", "kokoro_tts":
		return "kokoro_tts", "", nil
	case "qwen3_tts", "silero_tts", "phonon_tts", "kitten_tts", "voxcpm2_tts", "piper_tts", "macos_say_tts":
		return trimmed, "", nil
	}
	engine, voice, ok := strings.Cut(trimmed, ":")
	engine = strings.TrimSpace(engine)
	voice = strings.TrimSpace(voice)
	if !ok || engine == "" || voice == "" {
		return "", "", fmt.Errorf("model must be auto or engine:voice")
	}
	if engine == "kokoro" {
		engine = "kokoro_tts"
	}
	switch engine {
	case "edge_tts", "piper_tts", "macos_say_tts", "elevenlabs_tts", "openrouter":
		return engine, voice, nil
	default:
		if managedLocalSpeechEngines[engine] {
			return engine, voice, nil
		}
		return "", "", fmt.Errorf("unsupported speech engine %q", engine)
	}
}

func effectiveCompletionModel(model string) string {
	if value := strings.TrimSpace(model); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv("AAGENT_TTS_ENGINE")); value != "" {
		return value
	}
	return "piper_tts"
}

func completionSpeechTools(modelID string) ([]string, error) {
	engine, _, err := parseSpeechModel(effectiveCompletionModel(modelID))
	if err != nil {
		return nil, err
	}
	// Explicit choices never silently send local text to a cloud fallback.
	if engine != "" {
		return []string{engine}, nil
	}
	return []string{"piper_tts", "macos_say_tts"}, nil
}

func (s *Server) shouldSkipSpeechTool(toolName, modelID string) bool {
	engine, _, err := parseSpeechModel(modelID)
	if err != nil {
		return true
	}
	if engine == toolName {
		return false
	}
	switch toolName {
	case "elevenlabs_tts":
		return s == nil || s.resolveElevenLabsAPIKey() == ""
	case "macos_say_tts":
		return runtime.GOOS != "darwin"
	default:
		return false
	}
}

func (s *Server) handleListSpeechModels(w http.ResponseWriter, r *http.Request) {
	registered := func(name string) bool {
		_, ok := s.speechEngineTool(name)
		return ok
	}
	edgeOK := registered("edge_tts") && integrationtools.EdgeTTSAvailable()
	piperOK := registered("piper_tts")
	macosOK := registered("macos_say_tts") && runtime.GOOS == "darwin"
	elevenOK := registered("elevenlabs_tts") && s.resolveElevenLabsAPIKey() != ""

	available := map[string]bool{
		"":               true,
		"kokoro_tts":     registered("kokoro_tts") && speechengine.Available("kokoro"),
		"qwen3_tts":      registered("qwen3_tts") && speechengine.Available("qwen3_tts"),
		"silero_tts":     registered("silero_tts") && speechengine.Available("silero_tts"),
		"phonon_tts":     registered("phonon_tts") && speechengine.Available("phonon_tts"),
		"kitten_tts":     registered("kitten_tts") && speechengine.Available("kitten_tts"),
		"voxcpm2_tts":    registered("voxcpm2_tts") && speechengine.Available("voxcpm2_tts"),
		"edge_tts":       edgeOK,
		"piper_tts":      piperOK,
		"macos_say_tts":  macosOK,
		"elevenlabs_tts": elevenOK,
	}

	seen := map[string]struct{}{}
	out := make([]speechModel, 0, len(recommendedSpeechModels)+8)
	for _, model := range recommendedSpeechModels {
		if !available[model.Engine] && !managedLocalSpeechEngines[model.Engine] {
			continue
		}
		model.Available = available[model.Engine]
		if model.Source == "" {
			model.Source = speechengine.SourceLocal
		}
		out = append(out, model)
		seen[model.ID] = struct{}{}
	}

	if piperOK {
		for _, voice := range piperVoiceOptions() {
			id := "piper_tts:" + voice.ID
			if _, ok := seen[id]; ok {
				continue
			}
			out = append(out, speechModel{
				ID:        id,
				Label:     "Piper " + voice.ID,
				Engine:    "piper_tts",
				Voice:     voice.ID,
				Languages: piperModelLanguages(voice.ID),
				Quality:   "medium",
				Available: true,
				Source:    speechengine.SourceLocal,
			})
			seen[id] = struct{}{}
		}
	}

	if s.resolveOpenRouterAPIKey() != "" {
		if models, err := fetchOpenRouterCatalog(r.Context(), s.openRouterModelsClient, s.resolveOpenRouterAPIKey(), "speech"); err == nil {
			for _, model := range models {
				id := "openrouter:" + model.ID
				if _, ok := seen[id]; ok {
					continue
				}
				label := model.Name
				if label == "" {
					label = model.ID
				}
				out = append(out, speechModel{
					ID:        id,
					Label:     label,
					Engine:    "openrouter",
					Voice:     model.ID,
					Quality:   "high",
					Available: true,
					Source:    speechengine.SourceCloud,
				})
				seen[id] = struct{}{}
			}
		}
	}

	s.jsonResponse(w, http.StatusOK, speechModelsResponse{Models: out})
}

func piperModelLanguages(id string) []string {
	lower := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.HasPrefix(lower, "ru"):
		return []string{"ru"}
	case strings.HasPrefix(lower, "en"):
		return []string{"en"}
	default:
		return nil
	}
}

// speechEngineTool finds an engine-specific TTS implementation. Engines are not model-facing tools,
// so they live outside the tool manager; a manager registration still wins (used by tests/overrides).
func (s *Server) speechEngineTool(name string) (tools.Tool, bool) {
	if s == nil {
		return nil, false
	}
	if s.toolManager != nil {
		if tool, ok := s.toolManager.Get(name); ok {
			return tool, true
		}
	}
	s.speechEnginesOnce.Do(func() {
		workDir := ""
		if s.toolManager != nil {
			workDir = s.toolManager.WorkDir()
		}
		s.speechEngines = integrationtools.SpeechEngineTools(workDir, s.store, s.speechClips)
	})
	tool, ok := s.speechEngines[name]
	return tool, ok
}

func (s *Server) executeSpeechEngine(ctx context.Context, name string, payload json.RawMessage) (*tools.Result, error) {
	tool, ok := s.speechEngineTool(name)
	if !ok {
		return nil, fmt.Errorf("speech engine %q is not available", name)
	}
	return tool.Execute(ctx, payload)
}
