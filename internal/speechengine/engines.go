package speechengine

import "strings"

const (
	EngineParakeet   = "parakeet"
	EngineMoonshine  = "moonshine"
	EngineWhisperKit = "whisperkit"
	EngineTinyASR    = "tinyasr"
	EngineKokoro     = "kokoro"
	EngineQwen3TTS   = "qwen3_tts"
	EngineSileroTTS  = "silero_tts"
	EnginePhononTTS  = "phonon_tts"
	EngineKittenTTS  = "kitten_tts"
	EngineVoxCPM2TTS = "voxcpm2_tts"
)

func normalizeEngineID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func isTranscribeEngine(engine string) bool {
	switch normalizeEngineID(engine) {
	case EngineParakeet, EngineMoonshine, EngineWhisperKit, EngineTinyASR:
		return true
	default:
		return false
	}
}

func isSynthesizeEngine(engine string) bool {
	switch normalizeEngineID(engine) {
	case EngineKokoro, EngineQwen3TTS, EngineSileroTTS, EnginePhononTTS, EngineKittenTTS, EngineVoxCPM2TTS:
		return true
	default:
		return false
	}
}
