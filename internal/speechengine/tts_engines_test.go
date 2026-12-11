package speechengine

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNewTTSEnginesAreRecognizedAndConfigured(t *testing.T) {
	t.Setenv("AAGENT_SPEECH_KITTEN_TTS_MODEL", "")
	cases := map[string]struct {
		model   string
		command []string
	}{
		EnginePhononTTS:  {"gradium/phonon-31m-en", []string{"phonon-tts"}},
		EngineKittenTTS:  {"KittenML/kitten-tts-2-mini", []string{"kitten-tts"}},
		EngineVoxCPM2TTS: {"mlx-community/VoxCPM2-8bit", []string{"tts", "--engine", "voxcpm2_tts"}},
	}
	for engine, want := range cases {
		if !isSynthesizeEngine(" " + strings.ToUpper(engine) + " ") {
			t.Errorf("%s is not a synthesize engine", engine)
		}
		if got := ConfiguredModel(engine); got != want.model {
			t.Errorf("ConfiguredModel(%s) = %q, want %q", engine, got, want.model)
		}
		if got := ttsScriptCommand(engine); !reflect.DeepEqual(got, want.command) {
			t.Errorf("ttsScriptCommand(%s) = %v, want %v", engine, got, want.command)
		}
		if base := filepath.Base(engineModelDir(engine, want.model)); !strings.HasPrefix(base, "models--") {
			t.Errorf("engineModelDir(%s) = %q, want a hub cache folder", engine, base)
		}
	}
	t.Setenv("AAGENT_SPEECH_KITTEN_TTS_MODEL", "KittenML/custom")
	if got := ConfiguredModel(EngineKittenTTS); got != "KittenML/custom" {
		t.Errorf("env override ignored: %q", got)
	}
}

func TestNewTTSEnginesLanguageHandling(t *testing.T) {
	dir := t.TempDir()
	helper := writeFakePythonHelper(t, dir)
	t.Setenv("AAGENT_SPEECH_PYTHON", writeFakePythonRunner(t, dir, helper))
	t.Setenv("AAGENT_SPEECH_MLX_SCRIPT", helper)

	if _, err := SynthesizeWithLanguage(context.Background(), EnginePhononTTS, "привет", "ru"); !errors.Is(err, ErrUnsupportedLanguage) {
		t.Fatalf("phonon ru: expected ErrUnsupportedLanguage, got %v", err)
	}
	if _, err := SynthesizeWithLanguage(context.Background(), EngineKittenTTS, "hello", "xx"); !errors.Is(err, ErrUnsupportedLanguage) {
		t.Fatalf("kitten xx: expected ErrUnsupportedLanguage, got %v", err)
	}
	for lang, want := range map[string]string{"": "en", "ru-RU": "ru", "auto": "en"} {
		if got, err := kittenTTSLanguage(lang); err != nil || got != want {
			t.Errorf("kittenTTSLanguage(%q) = (%q, %v), want %q", lang, got, err, want)
		}
	}
	for _, engine := range []string{EnginePhononTTS, EngineKittenTTS, EngineVoxCPM2TTS} {
		audio, err := SynthesizeWithLanguage(context.Background(), engine, "hello", "en")
		if err != nil || len(audio) < 12 || string(audio[:4]) != "RIFF" {
			t.Errorf("%s: expected WAV payload, got len=%d err=%v", engine, len(audio), err)
		}
	}
}

func TestCPUTTSEngineStatusReportsMissingPackage(t *testing.T) {
	p := testPlatform(t, &fakeRunner{})
	probe := mlxProbeResult{ready: true, missing: []string{"ptts"}}
	if status := cpuTTSEngineStatus(p, EnginePhononTTS, "Phonon 31M", "m", "ptts", probe); status.RuntimeReady || !strings.Contains(status.Detail, "ptts") {
		t.Errorf("phonon should not be ready without ptts: %+v", status)
	}
	if status := cpuTTSEngineStatus(p, EngineKittenTTS, "Kitten TTS 2 Mini", "m", "kittenml", probe); !status.RuntimeReady {
		t.Errorf("kitten should be ready: %+v", status)
	}
}
