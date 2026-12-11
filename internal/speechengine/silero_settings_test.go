package speechengine

import "testing"

func TestConfigureSileroUsesSettingsAndIgnoresEnv(t *testing.T) {
	t.Setenv(SettingSileroTTSVoice, "baya")
	t.Setenv(SettingSileroTTSPutYo, "false")

	ConfigureSilero(map[string]string{SettingSileroTTSVoice: "aidar", SettingSileroTTSPutAccent: "false"})
	got := currentSileroSettings()

	if got.voice != "aidar" {
		t.Fatalf("voice = %q, want saved setting aidar", got.voice)
	}
	if got.model != defaultSileroTTSModel || got.sampleRate != "48000" {
		t.Fatalf("defaults not applied: model=%q sampleRate=%q", got.model, got.sampleRate)
	}
	if got.putAccent {
		t.Fatal("putAccent should follow saved setting false")
	}
	if !got.putYo {
		t.Fatal("putYo must ignore env override and default to true")
	}
}
