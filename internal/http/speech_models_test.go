package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/tools"
)

func TestListSpeechModelsIncludesAvailableEngines(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "")
	clipStore := speechcache.New(0)
	manager := tools.NewManager(".")
	manager.Register(&fakeSpeechTool{name: "piper_tts", store: clipStore})
	manager.Register(&fakeSpeechTool{name: "macos_say_tts", store: clipStore})
	server := &Server{toolManager: manager, speechClips: clipStore}

	req := httptest.NewRequest(http.MethodGet, "/speech/models", nil)
	w := httptest.NewRecorder()
	server.handleListSpeechModels(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}

	var payload speechModelsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	byID := map[string]speechModel{}
	for _, model := range payload.Models {
		byID[model.ID] = model
	}
	if _, ok := byID["auto"]; !ok {
		t.Fatalf("auto model missing: %s", w.Body.String())
	}
	piper, ok := byID["piper_tts:ru_RU-ruslan-medium"]
	if !ok || piper.Engine != "piper_tts" || !piper.Available {
		t.Fatalf("piper Russian model missing or unavailable: %+v", piper)
	}
	if _, ok := byID["edge_tts:en-US-EmmaMultilingualNeural"]; ok {
		t.Fatal("unregistered edge models should be omitted")
	}
}

func TestParseSpeechModel(t *testing.T) {
	engine, voice, err := parseSpeechModel("piper_tts:en_US-ryan-high")
	if err != nil || engine != "piper_tts" || voice != "en_US-ryan-high" {
		t.Fatalf("got %q %q %v", engine, voice, err)
	}
	if _, _, err := parseSpeechModel(""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseSpeechModel("auto"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseSpeechModel("nope"); err == nil {
		t.Fatal("expected invalid model error")
	}
	if _, _, err := parseSpeechModel("nope:voice"); err == nil || !strings.Contains(err.Error(), "unsupported speech engine") {
		t.Fatalf("expected unsupported engine error, got %v", err)
	}
	for id, want := range map[string]string{
		"kitten_tts:Martha":                 "kitten_tts|Martha",
		"phonon_tts:Easton":                 "phonon_tts|Easton",
		"voxcpm2_tts:A deep, slow narrator": "voxcpm2_tts|A deep, slow narrator",
		"silero_tts:baya":                   "silero_tts|baya",
		"qwen3_tts:Ryan":                    "qwen3_tts|Ryan",
		"kokoro:af_heart":                   "kokoro_tts|af_heart",
		"kokoro_tts:af_heart":               "kokoro_tts|af_heart",
	} {
		engine, voice, err := parseSpeechModel(id)
		if err != nil || engine+"|"+voice != want {
			t.Errorf("parseSpeechModel(%q) = %q %q %v, want %s", id, engine, voice, err, want)
		}
	}
}

func TestCompletionPayloadCarriesVoiceToLocalEngines(t *testing.T) {
	payload, err := completionSpeechPayload(speechCompletionRequest{Text: "hi", Model: "kitten_tts:Martha"}, "kitten_tts")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(payload, &got); err != nil || got["voice"] != "Martha" {
		t.Fatalf("payload %s, err %v", payload, err)
	}
}

func TestTTSToolModelAppliesVoiceToConfiguredEngine(t *testing.T) {
	cases := []struct{ configured, engine, voice, want string }{
		{"kitten_tts", "", "", ""},
		{"kitten_tts", "", "Iris", "kitten_tts:Iris"},
		{"kitten_tts:Martha", "", "Iris", "kitten_tts:Iris"},
		{"openrouter:openai/tts", "", "Iris", "openrouter:openai/tts"},
		{"elevenlabs_tts:eleven_turbo_v2_5", "", "Iris", "elevenlabs_tts:eleven_turbo_v2_5"},
		{"kitten_tts", "phonon_tts", "", "phonon_tts"},
		{"kitten_tts", "phonon_tts", "Easton", "phonon_tts:Easton"},
		{"kitten_tts", "edge_tts:ru-RU-DmitryNeural", "Iris", "edge_tts:ru-RU-DmitryNeural"},
	}
	for _, tc := range cases {
		t.Setenv("AAGENT_TTS_ENGINE", tc.configured)
		if got := ttsToolModel(tc.engine, tc.voice); got != tc.want {
			t.Errorf("configured %q engine %q voice %q: got %q, want %q", tc.configured, tc.engine, tc.voice, got, tc.want)
		}
	}
}
