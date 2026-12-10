package chromenano

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	modelDirName  = "OptGuideOnDeviceModel"
	weightsName   = "weights.bin"
	DefaultModel  = "gemini-nano"
	ContextWindow = 6144
)

type ModelFile struct {
	Found     bool   `json:"found"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	Channel   string `json:"channel,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

type DetectEnv struct {
	GOOS          string
	Home          string
	LocalAppData  string
	XDGConfigHome string
}

type profileRoot struct {
	Channel string
	Path    string
}

func DefaultDetectEnv() DetectEnv {
	home, _ := os.UserHomeDir()
	return DetectEnv{
		GOOS:          runtime.GOOS,
		Home:          home,
		LocalAppData:  os.Getenv("LOCALAPPDATA"),
		XDGConfigHome: os.Getenv("XDG_CONFIG_HOME"),
	}
}

func profileRoots(env DetectEnv) []profileRoot {
	switch env.GOOS {
	case "darwin":
		if env.Home == "" {
			return nil
		}
		base := filepath.Join(env.Home, "Library", "Application Support", "Google")
		return []profileRoot{
			{"stable", filepath.Join(base, "Chrome")},
			{"beta", filepath.Join(base, "Chrome Beta")},
			{"dev", filepath.Join(base, "Chrome Dev")},
			{"canary", filepath.Join(base, "Chrome Canary")},
		}
	case "windows":
		local := env.LocalAppData
		if local == "" && env.Home != "" {
			local = filepath.Join(env.Home, "AppData", "Local")
		}
		if local == "" {
			return nil
		}
		base := filepath.Join(local, "Google")
		return []profileRoot{
			{"stable", filepath.Join(base, "Chrome", "User Data")},
			{"beta", filepath.Join(base, "Chrome Beta", "User Data")},
			{"dev", filepath.Join(base, "Chrome Dev", "User Data")},
			{"canary", filepath.Join(base, "Chrome SxS", "User Data")},
		}
	default:
		base := env.XDGConfigHome
		if base == "" && env.Home != "" {
			base = filepath.Join(env.Home, ".config")
		}
		if base == "" {
			return nil
		}
		return []profileRoot{
			{"stable", filepath.Join(base, "google-chrome")},
			{"beta", filepath.Join(base, "google-chrome-beta")},
			{"dev", filepath.Join(base, "google-chrome-unstable")},
		}
	}
}

func DetectModelFile(env DetectEnv) ModelFile {
	var best ModelFile
	for _, root := range profileRoots(env) {
		entries, err := os.ReadDir(filepath.Join(root.Path, modelDirName))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(root.Path, modelDirName, entry.Name(), weightsName)
			info, err := os.Stat(path)
			if err != nil || info.IsDir() || info.Size() == 0 {
				continue
			}
			if best.Found && compareVersions(entry.Name(), best.Version) <= 0 {
				continue
			}
			best = ModelFile{Found: true, Path: path, Version: entry.Name(), Channel: root.Channel, SizeBytes: info.Size()}
		}
	}
	return best
}

func compareVersions(a, b string) int {
	left := strings.Split(a, ".")
	right := strings.Split(b, ".")
	for i := 0; i < len(left) || i < len(right); i++ {
		l, r := versionPart(left, i), versionPart(right, i)
		if l != r {
			if l < r {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}

func versionPart(parts []string, i int) int {
	if i >= len(parts) {
		return -1
	}
	n, err := strconv.Atoi(parts[i])
	if err != nil {
		return -1
	}
	return n
}
