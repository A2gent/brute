package speechengine

import (
	"strings"
	"sync/atomic"
)

const (
	SettingSileroTTSModel      = "AAGENT_SPEECH_SILERO_TTS_MODEL"
	SettingSileroTTSVoice      = "AAGENT_SPEECH_SILERO_TTS_VOICE"
	SettingSileroTTSLanguage   = "AAGENT_SPEECH_SILERO_TTS_LANGUAGE"
	SettingSileroTTSSampleRate = "AAGENT_SPEECH_SILERO_TTS_SAMPLE_RATE"
	SettingSileroTTSPutAccent  = "AAGENT_SPEECH_SILERO_TTS_PUT_ACCENT"
	SettingSileroTTSPutYo      = "AAGENT_SPEECH_SILERO_TTS_PUT_YO"
)

type sileroSettings struct {
	model      string
	voice      string
	language   string
	sampleRate string
	putAccent  bool
	putYo      bool
}

var activeSileroSettings atomic.Pointer[sileroSettings]

// ConfigureSilero takes Silero TTS options from the saved agent settings; env vars are not read.
func ConfigureSilero(settings map[string]string) {
	putAccent, putYo := true, true
	if strings.EqualFold(strings.TrimSpace(settings[SettingSileroTTSPutAccent]), "false") {
		putAccent = false
	}
	if strings.EqualFold(strings.TrimSpace(settings[SettingSileroTTSPutYo]), "false") {
		putYo = false
	}
	activeSileroSettings.Store(&sileroSettings{
		model:      settingOrDefault(settings, SettingSileroTTSModel, defaultSileroTTSModel),
		voice:      settingOrDefault(settings, SettingSileroTTSVoice, defaultSileroTTSVoice),
		language:   settingOrDefault(settings, SettingSileroTTSLanguage, defaultSileroTTSLang),
		sampleRate: settingOrDefault(settings, SettingSileroTTSSampleRate, "48000"),
		putAccent:  putAccent,
		putYo:      putYo,
	})
}

func currentSileroSettings() sileroSettings {
	if s := activeSileroSettings.Load(); s != nil {
		return *s
	}
	ConfigureSilero(nil)
	return *activeSileroSettings.Load()
}

func settingOrDefault(settings map[string]string, key, fallback string) string {
	if value := strings.TrimSpace(settings[key]); value != "" {
		return value
	}
	return fallback
}
