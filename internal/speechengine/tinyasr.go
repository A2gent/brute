package speechengine

import (
	"compress/gzip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	tinyASRRepoURL = "https://github.com/dkaraush/tinyasr.git"
	// The library and the model files are pinned together: the .tzf format changes between releases.
	tinyASRCommit        = "c2e03f26442ab2e4b9e14c3919a85eede2f86d84"
	tinyASRModelRepo     = "TelegramMessenger/TinyASR"
	tinyASRModelRevision = "0b8ad96c026b90e3d47e20fa2b3d7b0c87a68239"
	tinyASRVADFile       = "silero_vad.onnx"
	tinyASRLanguageFile  = "tinylid.bin"
)

//go:embed scripts/tinyasr-cli/Cargo.toml
var tinyASRCargoManifest []byte

//go:embed scripts/tinyasr-cli/main.rs
var tinyASRMainSource []byte

var tinyASRModelBaseURL = "https://huggingface.co/" + tinyASRModelRepo + "/resolve/" + tinyASRModelRevision + "/models/"

// tinyASRPacks are the published models; each is named after the languages it recognizes.
// When several packs know a language, the first one wins.
var tinyASRPacks = []string{
	"en-ru-uk", "en-es-it-pt", "fr-de", "nl-sv-no-da-is-af", "pl-cs-sk", "hu-fi-et", "lt-lv", "be",
	"bg-sr-hr-bs-sl-mk", "ro-sq", "el", "tr-az", "tt-ba", "kk-ky", "uz", "tk", "tg", "ka-hy", "mn",
	"ar", "he", "fa", "ku", "am", "zh", "yue", "ja", "ko", "vi", "th-lo", "my", "id-ms",
	"hi-mr-ur", "bn", "gu-bn-pa-si-or-as", "ta-te-kn-ml", "en-km", "en-fa",
}

const tinyASRDownloadTimeout = 10 * time.Minute

var tinyASRDownloadSlot = make(chan struct{}, 1)

func tinyASRDir(p *platformEnv) string {
	return filepath.Join(p.dataPath, "speech", "tinyasr")
}

func tinyASRBin(p *platformEnv) string {
	return filepath.Join(tinyASRDir(p), "bin", "brute-tinyasr")
}

func tinyASRModelDir(p *platformEnv) string {
	return filepath.Join(tinyASRDir(p), "models--"+strings.ReplaceAll(tinyASRModelRepo, "/", "--"))
}

func tinyASRSupported(p *platformEnv) bool {
	return isDarwin(p) || p.goos == "linux"
}

// selectTinyASRPack returns the pack and language to recognize with. An explicit language that the configured
// pack does not know switches to a pack that does, since every pack covers only a few languages.
func selectTinyASRPack(configured, requested string) (pack, language string, err error) {
	if !slices.Contains(tinyASRPacks, configured) {
		return "", "", fmt.Errorf("unknown TinyASR model %q", configured)
	}
	language = normalizeLanguage(requested)
	switch language {
	case "":
		return configured, "auto", nil
	case "nb", "nn":
		language = "no"
	}
	for _, candidate := range append([]string{configured}, tinyASRPacks...) {
		if slices.Contains(strings.Split(candidate, "-"), language) {
			return candidate, language, nil
		}
	}
	return "", "", fmt.Errorf("%w: tinyasr does not support %q", ErrUnsupportedLanguage, requested)
}

func transcribeTinyASR(ctx context.Context, configured, audioPath string, opts TranscribeOptions) (string, error) {
	if wantsTranslation(opts) {
		return "", fmt.Errorf("%w: tinyasr only supports transcription", ErrTranslationNotSupported)
	}
	pack, language, err := selectTinyASRPack(configured, opts.Language)
	if err != nil {
		return "", err
	}
	p := currentPlatform()
	bin := tinyASRBin(p)
	if !pathIsExecutable(bin) {
		return "", ErrTinyASRNotInstalled
	}
	ffmpeg := resolveFFmpegForPlatform(p)
	if ffmpeg == "" {
		return "", errors.New("ffmpeg is required for tinyasr")
	}

	startProgress(EngineTinyASR)
	defer finishProgress(EngineTinyASR)
	files := []string{pack + ".tzf", tinyASRVADFile, tinyASRLanguageFile}
	args := make([]string, 0, len(files)+2)
	for _, name := range files {
		path, err := ensureTinyASRFile(ctx, tinyASRModelDir(p), name)
		if err != nil {
			return "", err
		}
		args = append(args, path)
	}

	pcm, err := os.CreateTemp("", "aagent-tinyasr-*.s16le")
	if err != nil {
		return "", fmt.Errorf("create tinyasr audio temp file: %w", err)
	}
	_ = pcm.Close()
	defer os.Remove(pcm.Name())
	if _, err := runExternal(ctx, ffmpeg, "-nostdin", "-v", "error", "-y", "-i", audioPath, "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le", pcm.Name()); err != nil {
		return "", err
	}

	updateProgress(EngineTinyASR, func(p *Progress) { p.Phase = PhaseTranscribing; p.Detail = pack; p.Percent = 0 })
	result, err := runExternal(ctx, bin, append(args, pcm.Name(), language)...)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(result.stdout))
	if text == "" {
		return "", ErrEmptyTranscript
	}
	return text, nil
}

func ensureTinyASRFile(ctx context.Context, dir, name string) (string, error) {
	path := filepath.Join(dir, name)
	if pathExists(path) {
		return path, nil
	}
	ctx, cancel := context.WithTimeout(ctx, tinyASRDownloadTimeout)
	defer cancel()
	select {
	case tinyASRDownloadSlot <- struct{}{}:
		defer func() { <-tinyASRDownloadSlot }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if pathExists(path) {
		return path, nil
	}
	if err := downloadTinyASRFile(ctx, path, name); err != nil {
		return "", fmt.Errorf("download TinyASR model %s: %w", name, err)
	}
	return path, nil
}

func downloadTinyASRFile(ctx context.Context, path, name string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tinyASRModelBaseURL+name+".gz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	partial := path + ".incomplete"
	out, err := os.Create(partial)
	if err != nil {
		return err
	}
	defer os.Remove(partial)
	defer out.Close()

	updateProgress(EngineTinyASR, func(p *Progress) {
		p.Phase, p.Detail, p.ModelPath = PhaseDownloading, name, filepath.Dir(path)
		p.DownloadedBytes, p.TotalBytes, p.Percent = 0, max(resp.ContentLength, 0), 0
	})
	unpacked, err := gzip.NewReader(io.TeeReader(resp.Body, tinyASRDownloadProgress{}))
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, unpacked); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(partial, path)
}

type tinyASRDownloadProgress struct{}

func (tinyASRDownloadProgress) Write(data []byte) (int, error) {
	updateProgress(EngineTinyASR, func(p *Progress) {
		p.DownloadedBytes += int64(len(data))
		if p.TotalBytes > 0 {
			p.Percent = float64(min(99, int(p.DownloadedBytes*100/p.TotalBytes)))
		}
	})
	return len(data), nil
}

func inspectTinyASRDependency(p *platformEnv) DependencyStatus {
	dep := DependencyStatus{ID: ComponentTinyASR, Label: "TinyASR (Telegram)", Supported: tinyASRSupported(p)}
	if !dep.Supported {
		dep.Detail = "TinyASR is supported on macOS and Linux"
		return dep
	}
	if bin := tinyASRBin(p); pathIsExecutable(bin) {
		dep.Path = bin
		dep.Installed = true
		dep.Detail = "TinyASR runtime found"
		return dep
	}
	dep.Installable = resolveCargo(p) != "" || homebrewSupported(p)
	dep.Detail = "Builds the TinyASR runtime from source with Rust"
	if !dep.Installable {
		dep.Detail = "Install Rust (https://rustup.rs) to build the TinyASR runtime"
	}
	return dep
}

func tinyASRReady(p *platformEnv) bool {
	return pathIsExecutable(tinyASRBin(p)) && resolveFFmpegForPlatform(p) != ""
}

func tinyASREngineStatus(p *platformEnv, model string) EngineStatus {
	ready := tinyASRReady(p)
	detail := "TinyASR runtime and FFmpeg are required; install them on the Dependencies tab"
	if ready {
		detail = "TinyASR runtime ready (model downloaded on first use)"
	}
	return EngineStatus{
		ID:           EngineTinyASR,
		Label:        "TinyASR (Telegram)",
		Kind:         "stt",
		Model:        model,
		RuntimeID:    ComponentTinyASR,
		Supported:    tinyASRSupported(p),
		RuntimeReady: ready,
		Detail:       detail,
	}
}

func resolveCargo(p *platformEnv) string {
	if path, err := p.lookPath("cargo"); err == nil && pathIsExecutable(path) {
		return path
	}
	dirs := brewBinDirsForPlatform(p)
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append([]string{filepath.Join(home, ".cargo", "bin")}, dirs...)
	}
	for _, dir := range dirs {
		if path := filepath.Join(dir, "cargo"); pathIsExecutable(path) {
			return path
		}
	}
	return ""
}

func (i *Installer) installTinyASR(ctx context.Context) error {
	p := i.platform
	if resolveCargo(p) == "" {
		if !homebrewSupported(p) {
			return errors.New("cargo not found; install Rust from https://rustup.rs")
		}
		if err := i.installHomebrewPackage(ctx, "rust"); err != nil {
			return err
		}
	}
	cargo := resolveCargo(p)
	if cargo == "" {
		return errors.New("cargo not found")
	}
	bin := tinyASRBin(p)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	build, err := os.MkdirTemp(tinyASRDir(p), "build-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(build)

	source, cli, target := filepath.Join(build, "tinyasr"), filepath.Join(build, "cli"), filepath.Join(build, "target")
	if err := os.Mkdir(cli, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cli, "Cargo.toml"), tinyASRCargoManifest, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cli, "main.rs"), tinyASRMainSource, 0o644); err != nil {
		return err
	}
	// cargo finds rustc through PATH, which lacks Homebrew when Brute is started from the GUI.
	env := append(os.Environ(), "PATH="+filepath.Dir(cargo)+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The repository carries over 1 GB of models, so only the sources are fetched.
	for _, command := range [][]string{
		{"git", "clone", "--quiet", "--depth", "1", "--filter=blob:none", "--sparse", "--no-checkout", tinyASRRepoURL, source},
		{"git", "-C", source, "fetch", "--quiet", "--depth", "1", "--filter=blob:none", "origin", tinyASRCommit},
		{"git", "-C", source, "sparse-checkout", "set", "src"},
		{"git", "-C", source, "checkout", "--quiet", tinyASRCommit},
		{cargo, "build", "--release", "--manifest-path", filepath.Join(cli, "Cargo.toml"), "--target-dir", target},
	} {
		i.appendLog("running: " + strings.Join(command, " "))
		if _, _, err := runCommand(ctx, p, command[0], command[1:], i.appendLog, env); err != nil {
			return fmt.Errorf("%s failed: %w", filepath.Base(command[0]), err)
		}
	}
	return os.Rename(filepath.Join(target, "release", filepath.Base(bin)), bin)
}
