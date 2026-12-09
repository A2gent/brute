package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"
)

const (
	installModeSource  = "source"
	installModeRelease = "release"
	releaseTag         = "latest"
)

var (
	githubAPIBaseURL = "https://api.github.com"
	githubWebBaseURL = "https://github.com"
	releaseGOOS      = runtime.GOOS
	releaseGOARCH    = runtime.GOARCH
)

func releaseRepo() string {
	if repo := strings.TrimSpace(os.Getenv("BRUTE_GITHUB_REPO")); repo != "" {
		return repo
	}
	return "A2gent/brute"
}

// Mirrors prebuilt_asset in install-from-github.sh.
// Mirrors install.ps1 for windows.
func releaseAssetName() string {
	switch releaseGOOS + "/" + releaseGOARCH {
	case "linux/amd64":
		return "brute-linux-amd64"
	case "linux/arm64":
		return "brute-linux-arm64"
	case "linux/arm":
		return "brute-linux-armv6"
	case "windows/amd64":
		return "brute-windows-amd64.exe"
	case "windows/arm64":
		return "brute-windows-arm64.exe"
	}
	return ""
}

func releaseBinaryMagic() []byte {
	if releaseGOOS == "windows" {
		return []byte("MZ")
	}
	return []byte("\x7fELF")
}

func bruteInstallMode(bruteDir string) string {
	switch {
	case bruteDir != "":
		return installModeSource
	case releaseAssetName() != "":
		return installModeRelease
	}
	return ""
}

func githubGet(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "brute-self-update")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return resp, nil
}

func fetchLatestReleaseCommit(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, selfUpdateFetchTimeout)
	defer cancel()
	resp, err := githubGet(ctx, fmt.Sprintf("%s/repos/%s/git/ref/tags/%s", githubAPIBaseURL, releaseRepo(), releaseTag))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", fmt.Errorf("release tag %q has no commit", releaseTag)
	}
	return ref.Object.SHA, nil
}

func (st *selfUpdateState) latestReleaseCommit(ctx context.Context, fetch bool) (string, error) {
	st.releaseMu.Lock()
	defer st.releaseMu.Unlock()
	if !fetch || time.Since(st.releaseCheckedAt) < selfUpdateFetchInterval {
		return st.releaseCommit, nil
	}
	commit, err := fetchLatestReleaseCommit(ctx)
	if err != nil {
		return st.releaseCommit, err
	}
	st.releaseCommit, st.releaseCheckedAt = commit, time.Now()
	return commit, nil
}

func downloadReleaseBinary(ctx context.Context, asset string) error {
	exe, err := selfUpdateExecutable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, selfUpdateBuildTimeout)
	defer cancel()
	resp, err := githubGet(ctx, fmt.Sprintf("%s/%s/releases/download/%s/%s", githubWebBaseURL, releaseRepo(), releaseTag, asset))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(data, releaseBinaryMagic()) {
		return fmt.Errorf("downloaded %s is not a %s executable", asset, releaseGOOS)
	}
	tmp := exe + ".update"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	return replaceExecutable(tmp, exe)
}

func (s *Server) updateBruteFromRelease(ctx context.Context, restart bool) (selfUpdateResponse, error) {
	result := selfUpdateResponse{Component: "brute"}
	asset := releaseAssetName()
	if asset == "" {
		return result, fmt.Errorf("no prebuilt release binary for %s/%s", releaseGOOS, releaseGOARCH)
	}
	s.selfUpdate.releaseMu.Lock()
	s.selfUpdate.releaseCheckedAt = time.Time{}
	s.selfUpdate.releaseMu.Unlock()
	latest, err := s.selfUpdate.latestReleaseCommit(ctx, true)
	if err != nil {
		return result, err
	}
	running := runningCommit()
	result.OldCommit, result.NewCommit = shortCommit(running), shortCommit(latest)
	switch {
	case sameCommit(running, latest):
		result.Status = "up_to_date"
		return result, nil
	case s.selfUpdate.restartPending.Load() && sameCommit(s.selfUpdate.builtCommit, latest):
		result.Status = "restart_scheduled"
		return result, nil
	}
	if err := downloadReleaseBinary(ctx, asset); err != nil {
		return result, err
	}
	return s.finishBinaryUpdate(result, latest, restart), nil
}
