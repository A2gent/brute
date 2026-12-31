package speechengine

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSelectTinyASRPack(t *testing.T) {
	for _, tc := range []struct{ configured, language, pack, want string }{
		{"en-ru-uk", "", "en-ru-uk", "auto"},
		{"en-ru-uk", "auto", "en-ru-uk", "auto"},
		{"en-ru-uk", "ru-RU", "en-ru-uk", "ru"},
		{"en-es-it-pt", "en", "en-es-it-pt", "en"},
		{"en-ru-uk", "et", "hu-fi-et", "et"},
		{"en-ru-uk", "nb", "nl-sv-no-da-is-af", "no"},
	} {
		pack, language, err := selectTinyASRPack(tc.configured, tc.language)
		if err != nil || pack != tc.pack || language != tc.want {
			t.Errorf("%s/%s: got %q %q %v", tc.configured, tc.language, pack, language, err)
		}
	}
	if _, _, err := selectTinyASRPack("en-ru-uk", "xx"); !errors.Is(err, ErrUnsupportedLanguage) {
		t.Errorf("unsupported language: %v", err)
	}
	if _, _, err := selectTinyASRPack("../../etc", "en"); err == nil {
		t.Error("unknown pack accepted")
	}
}

func TestTranscribeTinyASR(t *testing.T) {
	p := testPlatform(t, &fakeRunner{})
	p.goos, p.dataPath, p.brewDirs = "darwin", t.TempDir(), []string{t.TempDir()}
	p.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	withTestPlatform(t, p)
	audio := filepath.Join(t.TempDir(), "in.wav")
	if err := os.WriteFile(audio, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Transcribe(context.Background(), EngineTinyASR, audio, TranscribeOptions{}); !errors.Is(err, ErrTinyASRNotInstalled) {
		t.Fatalf("missing runtime: %v", err)
	}

	script := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script(tinyASRBin(p), "cat \"$1\" \"$2\" \"$3\"\necho \" $5\"\n")
	if Available(EngineTinyASR) {
		t.Fatal("ready without ffmpeg")
	}
	script(filepath.Join(p.brewDirs[0], "ffmpeg"), "exit 0\n")
	if !Available(EngineTinyASR) {
		t.Fatal("not ready with runtime and ffmpeg")
	}

	downloads := map[string]int{}
	truncated := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		downloads[name]++
		var body bytes.Buffer
		zw := gzip.NewWriter(&body)
		_, _ = zw.Write([]byte("[" + name + "]"))
		_ = zw.Close()
		if truncated {
			body.Truncate(body.Len() - 6)
		}
		_, _ = w.Write(body.Bytes())
	}))
	t.Cleanup(server.Close)
	oldURL := tinyASRModelBaseURL
	tinyASRModelBaseURL = server.URL + "/"
	t.Cleanup(func() { tinyASRModelBaseURL = oldURL })

	if _, err := Transcribe(context.Background(), EngineTinyASR, audio, TranscribeOptions{Language: "et"}); err == nil {
		t.Fatal("truncated model accepted")
	}
	if entries, _ := os.ReadDir(tinyASRModelDir(p)); len(entries) != 0 {
		t.Fatalf("broken download left files: %v", entries)
	}

	truncated = false
	want := "[hu-fi-et.tzf.gz][silero_vad.onnx.gz][tinylid.bin.gz] et"
	for range 2 {
		text, err := Transcribe(context.Background(), EngineTinyASR, audio, TranscribeOptions{Language: "et"})
		if err != nil || text != want {
			t.Fatalf("got %q, %v", text, err)
		}
	}
	if downloads["silero_vad.onnx.gz"] != 1 {
		t.Fatalf("model downloaded again: %v", downloads)
	}
	if _, size := ModelCacheInfo(EngineTinyASR, defaultTinyASRModel); size == 0 {
		t.Fatal("model size not reported")
	}
	if _, err := DeleteModelCache(EngineTinyASR, defaultTinyASRModel); err != nil {
		t.Fatal(err)
	}
	if !pathIsExecutable(tinyASRBin(p)) {
		t.Fatal("deleting models removed the runtime")
	}
}
