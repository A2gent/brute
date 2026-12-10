package chromenano

import (
	"os"
	"path/filepath"
	"testing"
)

func writeWeights(t *testing.T, dir string, size int) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, weightsName)
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDetectModelFile(t *testing.T) {
	t.Run("macOS stable profile", func(t *testing.T) {
		home := t.TempDir()
		path := writeWeights(t, filepath.Join(home, "Library", "Application Support", "Google", "Chrome", modelDirName, "2025.8.8.1141"), 16)
		got := DetectModelFile(DetectEnv{GOOS: "darwin", Home: home})
		if !got.Found || got.Path != path || got.Version != "2025.8.8.1141" || got.Channel != "stable" || got.SizeBytes != 16 {
			t.Fatalf("unexpected detection: %+v", got)
		}
	})

	t.Run("windows canary profile under LOCALAPPDATA", func(t *testing.T) {
		local := t.TempDir()
		path := writeWeights(t, filepath.Join(local, "Google", "Chrome SxS", "User Data", modelDirName, "2025.6.30.1229"), 8)
		got := DetectModelFile(DetectEnv{GOOS: "windows", LocalAppData: local})
		if !got.Found || got.Path != path || got.Channel != "canary" {
			t.Fatalf("unexpected detection: %+v", got)
		}
	})

	t.Run("windows falls back to home AppData", func(t *testing.T) {
		home := t.TempDir()
		path := writeWeights(t, filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", modelDirName, "1"), 8)
		got := DetectModelFile(DetectEnv{GOOS: "windows", Home: home})
		if got.Path != path {
			t.Fatalf("unexpected detection: %+v", got)
		}
	})

	t.Run("linux XDG config and newest version wins", func(t *testing.T) {
		xdg := t.TempDir()
		writeWeights(t, filepath.Join(xdg, "google-chrome", modelDirName, "2025.9.1.1"), 8)
		newest := writeWeights(t, filepath.Join(xdg, "google-chrome-beta", modelDirName, "2025.10.1.1"), 8)
		got := DetectModelFile(DetectEnv{GOOS: "linux", Home: "/nonexistent", XDGConfigHome: xdg})
		if got.Path != newest || got.Channel != "beta" {
			t.Fatalf("expected newest beta model, got %+v", got)
		}
	})

	t.Run("linux defaults to ~/.config", func(t *testing.T) {
		home := t.TempDir()
		path := writeWeights(t, filepath.Join(home, ".config", "google-chrome-unstable", modelDirName, "3"), 8)
		got := DetectModelFile(DetectEnv{GOOS: "linux", Home: home})
		if got.Path != path || got.Channel != "dev" {
			t.Fatalf("unexpected detection: %+v", got)
		}
	})

	t.Run("empty or missing weights are ignored", func(t *testing.T) {
		home := t.TempDir()
		writeWeights(t, filepath.Join(home, "Library", "Application Support", "Google", "Chrome", modelDirName, "1"), 0)
		if err := os.MkdirAll(filepath.Join(home, "Library", "Application Support", "Google", "Chrome", modelDirName, "2"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := DetectModelFile(DetectEnv{GOOS: "darwin", Home: home}); got.Found {
			t.Fatalf("expected no model, got %+v", got)
		}
	})

	t.Run("no home", func(t *testing.T) {
		if got := DetectModelFile(DetectEnv{GOOS: "darwin"}); got.Found {
			t.Fatalf("expected no model, got %+v", got)
		}
	})
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2025.10.1.1", "2025.9.1.1", 1},
		{"2025.9.1.1", "2025.10.1.1", -1},
		{"1.2", "1.2.0", -1},
		{"1.2.3", "1.2.3", 0},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
