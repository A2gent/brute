package speechengine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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

func TestSynthesizeWithVoiceOverridesConfiguredVoice(t *testing.T) {
	dir := t.TempDir()
	helper := writeFakePythonHelper(t, dir)
	argsFile := filepath.Join(dir, "args.json")
	t.Setenv("AAGENT_SPEECH_PYTHON", writeFakePythonRunner(t, dir, helper))
	t.Setenv("AAGENT_SPEECH_MLX_SCRIPT", helper)
	t.Setenv("FAKE_SPEECH_ARGS_FILE", argsFile)
	t.Setenv("AAGENT_SPEECH_KITTEN_TTS_VOICE", "Iris")
	t.Setenv("AAGENT_SPEECH_VOXCPM2_TTS_INSTRUCT", "A whisper")

	cases := []struct{ engine, voice, arg, want string }{
		{EngineKittenTTS, "Martha", "voice", "Martha"},
		{EngineKittenTTS, "", "voice", "Iris"},
		{EnginePhononTTS, "Other", "voice", "Other"},
		{EngineVoxCPM2TTS, "A deep narrator", "instruct", "A deep narrator"},
		{EngineVoxCPM2TTS, "", "instruct", "A whisper"},
		{EngineKokoro, "bf_emma", "voice", "bf_emma"},
		{EngineQwen3TTS, "Ryan", "voice", "Ryan"},
	}
	for _, tc := range cases {
		if _, err := SynthesizeWithVoice(context.Background(), tc.engine, "hello", "en", tc.voice); err != nil {
			t.Fatalf("%s %q: %v", tc.engine, tc.voice, err)
		}
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]interface{}
		if err := json.Unmarshal(raw, &got); err != nil || got[tc.arg] != tc.want {
			t.Errorf("%s %q: --%s = %v, want %q (err %v)", tc.engine, tc.voice, tc.arg, got[tc.arg], tc.want, err)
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

func TestSynthesizePassesDashLeadingTextVerbatim(t *testing.T) {
	dir := t.TempDir()
	helper := writeFakePythonHelper(t, dir)
	argsFile := filepath.Join(dir, "args.json")
	t.Setenv("AAGENT_SPEECH_PYTHON", writeFakePythonRunner(t, dir, helper))
	t.Setenv("AAGENT_SPEECH_MLX_SCRIPT", helper)
	t.Setenv("FAKE_SPEECH_ARGS_FILE", argsFile)

	for _, text := range []string{"---", "--output=x", "-5"} {
		if _, err := SynthesizeWithLanguage(context.Background(), EngineKittenTTS, text, "en"); err != nil {
			t.Fatalf("synthesize %q: %v", text, err)
		}
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Text != text {
			t.Errorf("text = %q, want %q", got.Text, text)
		}
	}
}
