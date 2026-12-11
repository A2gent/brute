package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/speechengine"
	"github.com/go-chi/chi/v5"
)

const (
	elevenLabsVoicesURL      = "https://api.elevenlabs.io/v1/voices"
	maxTranscribeAudioBytes  = 25 * 1024 * 1024
	defaultTranscribeTimeout = 20 * time.Minute
)

var recommendedPiperVoices = []string{
	"en_US-lessac-medium",
	"en_US-ryan-high",
	"en_GB-alan-medium",
	"de_DE-thorsten-medium",
	"fr_FR-siwis-medium",
	"es_ES-sharvard-medium",
	"it_IT-riccardo-x_low",
	"pt_BR-faber-medium",
	"ru_RU-ruslan-medium",
	"uk_UA-lada-x_low",
	"ja_JP-kokoro-medium",
	"zh_CN-huayan-medium",
}

type speechCompletionRequest struct {
	Code     string `json:"code,omitempty"`
	Text     string `json:"text"`
	Language string `json:"language,omitempty"`
	Model    string `json:"model,omitempty"`
}

type speechTranscribeResponse struct {
	Text string `json:"text"`
}

type elevenLabsVoice struct {
	VoiceID    string `json:"voice_id"`
	Name       string `json:"name"`
	PreviewURL string `json:"preview_url,omitempty"`
}

type elevenLabsVoicesResponse struct {
	Voices []elevenLabsVoice `json:"voices"`
}

type elevenLabsTTSRequest struct {
	Text          string                  `json:"text"`
	ModelID       string                  `json:"model_id"`
	VoiceSettings elevenLabsVoiceSettings `json:"voice_settings,omitempty"`
}

type elevenLabsVoiceSettings struct {
	Speed float64 `json:"speed,omitempty"`
}

type piperVoiceOption struct {
	ID        string `json:"id"`
	Installed bool   `json:"installed"`
	ModelPath string `json:"model_path,omitempty"`
}

func (s *Server) handleListSpeechVoices(w http.ResponseWriter, r *http.Request) {
	apiKey := s.resolveElevenLabsAPIKey()
	if apiKey == "" {
		s.errorResponse(w, http.StatusBadRequest, "ElevenLabs API key is not configured. Add an enabled ElevenLabs integration in Integrations.")
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, elevenLabsVoicesURL, nil)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to build ElevenLabs request: "+err.Error())
		return
	}
	req.Header.Set("xi-api-key", apiKey)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		s.errorResponse(w, http.StatusBadGateway, "Failed to fetch ElevenLabs voices: "+err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.proxyElevenLabsError(w, resp, "Failed to fetch ElevenLabs voices")
		return
	}

	var payload elevenLabsVoicesResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		s.errorResponse(w, http.StatusBadGateway, "Failed to decode ElevenLabs voices response: "+err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, payload.Voices)
}

func piperVoiceOptions() []piperVoiceOption {
	dataDir := resolveAAgentDataDirForHTTP()
	modelsDir := filepath.Join(dataDir, "tts", "piper", "models")

	installed := map[string]string{}
	_ = filepath.WalkDir(modelsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".onnx") {
			return nil
		}
		id := strings.TrimSuffix(d.Name(), ".onnx")
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		installed[id] = filepath.Clean(path)
		return nil
	})

	seen := map[string]struct{}{}
	out := make([]piperVoiceOption, 0, len(recommendedPiperVoices)+len(installed))

	for _, id := range recommendedPiperVoices {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, already := seen[trimmed]; already {
			continue
		}
		modelPath, ok := installed[trimmed]
		out = append(out, piperVoiceOption{
			ID:        trimmed,
			Installed: ok,
			ModelPath: modelPath,
		})
		seen[trimmed] = struct{}{}
	}

	installedIDs := make([]string, 0, len(installed))
	for id := range installed {
		if _, ok := seen[id]; ok {
			continue
		}
		installedIDs = append(installedIDs, id)
	}
	sort.Strings(installedIDs)
	for _, id := range installedIDs {
		out = append(out, piperVoiceOption{
			ID:        id,
			Installed: true,
			ModelPath: installed[id],
		})
	}
	return out
}

func (s *Server) handleListPiperVoices(w http.ResponseWriter, r *http.Request) {
	s.jsonResponse(w, http.StatusOK, piperVoiceOptions())
}

func (s *Server) handleCompletionSpeech(w http.ResponseWriter, r *http.Request) {
	var reqBody speechCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	text := strings.TrimSpace(reqBody.Text)
	if text == "" {
		s.errorResponse(w, http.StatusBadRequest, "text is required")
		return
	}
	reqBody.Language = strings.ToLower(strings.TrimSpace(reqBody.Language))
	if _, ok := openRouterSpeechModelID(effectiveCompletionModel(reqBody.Model)); ok && reqBody.Language == "auto" {
		reqBody.Language = ""
	}
	switch reqBody.Language {
	case "", "ru", "ru-ru", "en", "en-us":
	default:
		s.errorResponse(w, http.StatusBadRequest, "language must be ru or en")
		return
	}
	if reqBody.Code != "" {
		text = s.summarizeSpokenCode(r.Context(), text, reqBody.Code, reqBody.Language)
	}
	reqBody.Text = text
	result, synthErr := s.synthesizeSpeech(r.Context(), reqBody)
	if synthErr != nil {
		s.errorResponse(w, synthErr.status, synthErr.Error())
		return
	}
	w.Header().Set("Content-Type", result.ContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(result.Audio)
}

// speechSynthesisResult is synthesized audio. ClipID is set when the audio also lives in the speech clip cache.
type speechSynthesisResult struct {
	Audio       []byte
	ContentType string
	ClipID      string
}

type speechSynthesisError struct {
	status int
	err    error
}

func (e *speechSynthesisError) Error() string { return e.err.Error() }

func newSpeechSynthesisError(status int, format string, args ...interface{}) *speechSynthesisError {
	return &speechSynthesisError{status: status, err: fmt.Errorf(format, args...)}
}

// synthesizeSpeech turns text into audio with the engine configured in the Speech settings
// (AAGENT_TTS_ENGINE) unless request.Model names one. Chat read-aloud and Telegram voice replies both use it,
// so they always speak with the same engine and voice.
func (s *Server) synthesizeSpeech(ctx context.Context, reqBody speechCompletionRequest) (*speechSynthesisResult, *speechSynthesisError) {
	reqBody.Model = effectiveCompletionModel(reqBody.Model)
	engine, modelID, err := parseSpeechModel(reqBody.Model)
	if err != nil {
		return nil, newSpeechSynthesisError(http.StatusBadRequest, "%s", err.Error())
	}
	if engine == "openrouter" {
		audioPayload, contentType, synthErr := s.synthesizeOpenRouter(ctx, modelID, reqBody.Text, reqBody.Language)
		if synthErr != nil {
			status := http.StatusBadGateway
			if errors.Is(synthErr, errOpenRouterAPIKeyMissing) {
				status = http.StatusBadRequest
			}
			return nil, newSpeechSynthesisError(status, "%s", synthErr.Error())
		}
		return &speechSynthesisResult{Audio: audioPayload, ContentType: contentType}, nil
	}
	toolNames, err := completionSpeechTools(reqBody.Model)
	if err != nil {
		return nil, newSpeechSynthesisError(http.StatusBadRequest, "%s", err.Error())
	}
	// Single-language engines: for other text fall back to the default local chain instead of failing.
	if only := singleLanguageSpeechEngines[engine]; only != "" {
		lang := strings.ToLower(strings.Split(reqBody.Language, "-")[0])
		if lang == "" || lang == "auto" {
			lang = detectSpeechLanguage(reqBody.Text)
			reqBody.Language = lang
		}
		if lang != only {
			toolNames = []string{"piper_tts", "macos_say_tts"}
		}
	}
	if s.toolManager == nil {
		return nil, newSpeechSynthesisError(http.StatusServiceUnavailable, "Built-in speech tools are unavailable")
	}
	if s.speechClips == nil {
		return nil, newSpeechSynthesisError(http.StatusServiceUnavailable, "Speech clip store is unavailable")
	}

	errorsByTool := make([]string, 0, len(toolNames))
	for _, toolName := range toolNames {
		if s.shouldSkipSpeechTool(toolName, reqBody.Model) {
			continue
		}
		payload, err := completionSpeechPayload(reqBody, toolName)
		if err != nil {
			return nil, newSpeechSynthesisError(http.StatusInternalServerError, "Failed to build speech request payload: %s", err.Error())
		}
		result, execErr := s.executeSpeechEngine(ctx, toolName, payload)
		if execErr != nil {
			errorsByTool = append(errorsByTool, fmt.Sprintf("%s: %v", toolName, execErr))
			continue
		}
		if result == nil || !result.Success {
			message := "speech generation failed"
			if result != nil && strings.TrimSpace(result.Error) != "" {
				message = strings.TrimSpace(result.Error)
			}
			errorsByTool = append(errorsByTool, fmt.Sprintf("%s: %s", toolName, message))
			continue
		}

		clipID, expectedContentType := speechClipMetadata(result.Metadata)
		if clipID == "" {
			errorsByTool = append(errorsByTool, fmt.Sprintf("%s: did not return audio_clip metadata", toolName))
			continue
		}
		contentType, audioPayload, ok := s.speechClips.Load(clipID)
		if !ok || len(audioPayload) == 0 {
			errorsByTool = append(errorsByTool, fmt.Sprintf("%s: generated speech clip is unavailable", toolName))
			continue
		}
		if contentType == "" {
			contentType = expectedContentType
		}
		if contentType == "" {
			contentType = "audio/mpeg"
		}
		return &speechSynthesisResult{Audio: audioPayload, ContentType: contentType, ClipID: clipID}, nil
	}

	detail := strings.Join(errorsByTool, "; ")
	if detail == "" {
		detail = "no local TTS tools are registered"
	}
	return nil, newSpeechSynthesisError(http.StatusBadGateway, "Failed to synthesize completion audio with built-in TTS: %s", detail)
}

func speechClipMetadata(metadata map[string]interface{}) (string, string) {
	clipRaw, ok := metadata["audio_clip"]
	if !ok {
		return "", ""
	}
	clip, ok := clipRaw.(map[string]interface{})
	if !ok {
		return "", ""
	}
	clipID, _ := clip["clip_id"].(string)
	contentType, _ := clip["content_type"].(string)
	return strings.TrimSpace(clipID), strings.TrimSpace(contentType)
}
func (s *Server) handleGetSpeechClip(w http.ResponseWriter, r *http.Request) {
	clipID := strings.TrimSpace(chi.URLParam(r, "clipID"))
	if clipID == "" {
		s.errorResponse(w, http.StatusBadRequest, "clipID is required")
		return
	}
	if s.speechClips == nil {
		s.errorResponse(w, http.StatusNotFound, "Speech clip store is unavailable")
		return
	}

	contentType, payload, ok := s.speechClips.Load(clipID)
	if !ok {
		s.errorResponse(w, http.StatusNotFound, "Speech clip not found or expired")
		return
	}
	if contentType == "" {
		contentType = "audio/mpeg"
	}
	w.Header().Set("Content-Type", contentType)
	// ServeContent adds Content-Length and Range (206) support. WebKit-based
	// webviews (Tauri desktop on macOS) refuse to play <audio> without Range.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(payload))
}

func (s *Server) handleTranscribeSpeech(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), defaultTranscribeTimeout)
	defer cancel()

	r.Body = http.MaxBytesReader(w, r.Body, maxTranscribeAudioBytes+1024*1024)
	if err := r.ParseMultipartForm(maxTranscribeAudioBytes); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid multipart request: "+err.Error())
		return
	}

	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	requestedEngine := strings.TrimSpace(r.FormValue("engine"))
	if _, useOpenRouter := resolveOpenRouterSTT(requestedEngine); !useOpenRouter {
		if _, err := speechengine.ResolveSTTEngine(requestedEngine); err != nil {
			s.errorResponse(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	audioFile, audioHeader, err := r.FormFile("audio")
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "audio form field is required")
		return
	}
	defer audioFile.Close()

	limited := io.LimitReader(audioFile, maxTranscribeAudioBytes+1)
	audioPayload, err := io.ReadAll(limited)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to read audio payload: "+err.Error())
		return
	}
	if len(audioPayload) == 0 {
		s.errorResponse(w, http.StatusBadRequest, "audio payload is empty")
		return
	}
	if len(audioPayload) > maxTranscribeAudioBytes {
		s.errorResponse(w, http.StatusRequestEntityTooLarge, "audio payload exceeds 25MB limit")
		return
	}

	audioPath, cleanup, err := writeTempAudioUpload(audioPayload, audioHeader.Filename)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to persist audio payload: "+err.Error())
		return
	}
	defer cleanup()

	whisperAudioPath, whisperCleanup, err := convertAudioToWAVForWhisper(ctx, audioPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Failed to prepare audio for transcription: "+err.Error())
		return
	}
	if whisperCleanup != nil {
		defer whisperCleanup()
	}

	transcript, err := s.transcribePreparedAudio(ctx, requestedEngine, whisperAudioPath, audioHeader.Filename, speechengine.TranscribeOptions{
		Language:           r.FormValue("language"),
		TranslateToEnglish: parseOptionalBool(r.FormValue("translate_to_english")),
		Prompt:             r.FormValue("prompt"),
		Profile:            r.FormValue("profile"),
	})
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			status = http.StatusGatewayTimeout
		}
		s.errorResponse(w, status, err.Error())
		return
	}

	s.jsonResponse(w, http.StatusOK, speechTranscribeResponse{Text: transcript})
}

func parseOptionalBool(raw string) *bool {
	value := strings.TrimSpace(strings.ToLower(raw))
	switch value {
	case "":
		return nil
	case "1", "true", "yes", "on":
		b := true
		return &b
	case "0", "false", "no", "off":
		b := false
		return &b
	default:
		return nil
	}
}

func writeTempAudioUpload(payload []byte, filename string) (string, func(), error) {
	ext := sanitizeAudioUploadExtension(filename)
	tmp, err := os.CreateTemp("", "aagent-stt-*"+ext)
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() {
		_ = os.Remove(tmp.Name())
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return tmp.Name(), cleanup, nil
}

func sanitizeAudioUploadExtension(filename string) string {
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(filename)))
	switch ext {
	case ".wav", ".wave", ".m4a", ".mp3", ".webm", ".ogg", ".oga", ".opus", ".flac", ".aac", ".mp4", ".mpeg", ".mpga":
		return ext
	default:
		return ".audio"
	}
}

func (s *Server) resolveElevenLabsAPIKey() string {
	if s != nil && s.store != nil {
		integrations, err := s.store.ListIntegrations()
		if err == nil {
			for _, integration := range integrations {
				if integration == nil || !integration.Enabled || integration.Provider != "elevenlabs" {
					continue
				}
				apiKey := strings.TrimSpace(integration.Config["api_key"])
				if apiKey != "" {
					return apiKey
				}
			}
		}
	}

	return strings.TrimSpace(os.Getenv("ELEVENLABS_API_KEY"))
}

func (s *Server) proxyElevenLabsError(w http.ResponseWriter, upstream *http.Response, fallback string) {
	body, _ := io.ReadAll(io.LimitReader(upstream.Body, 8192))
	statusDetail := strings.TrimSpace(string(body))
	if statusDetail == "" {
		statusDetail = upstream.Status
	}
	s.errorResponse(w, upstream.StatusCode, fmt.Sprintf("%s: %s", fallback, statusDetail))
}

func resolveAAgentDataDirForHTTP() string {
	if raw := strings.TrimSpace(os.Getenv("AAGENT_DATA_PATH")); raw != "" {
		return filepath.Clean(raw)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return filepath.Clean(filepath.Join(".", ".aagent-data"))
	}
	return filepath.Join(homeDir, ".local", "share", "aagent")
}
