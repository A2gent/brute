package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func stubReleaseServer(t *testing.T, sha string, binary []byte) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/A2gent/brute/git/ref/tags/latest":
			_, _ = w.Write([]byte(`{"object":{"sha":"` + sha + `","type":"commit"}}`))
		case "/A2gent/brute/releases/download/latest/" + releaseAssetName():
			_, _ = w.Write(binary)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	oldAPI, oldWeb, oldOS, oldArch := githubAPIBaseURL, githubWebBaseURL, releaseGOOS, releaseGOARCH
	githubAPIBaseURL, githubWebBaseURL, releaseGOOS, releaseGOARCH = srv.URL, srv.URL, "linux", "arm64"
	t.Setenv("BRUTE_GITHUB_REPO", "")
	t.Cleanup(func() {
		githubAPIBaseURL, githubWebBaseURL, releaseGOOS, releaseGOARCH = oldAPI, oldWeb, oldOS, oldArch
	})
}

func TestBruteInstallMode(t *testing.T) {
	stubReleaseServer(t, "x", nil)
	if got := bruteInstallMode("/src/brute"); got != installModeSource {
		t.Fatalf("source dir: got %q", got)
	}
	if got := bruteInstallMode(""); got != installModeRelease {
		t.Fatalf("linux without source: got %q", got)
	}
	releaseGOOS = "darwin"
	if got := bruteInstallMode(""); got != "" {
		t.Fatalf("darwin without source: got %q", got)
	}
}

func TestUpdateBruteFromReleaseReplacesBinary(t *testing.T) {
	stubReleaseServer(t, "bbbbbbbbbb", []byte("\x7fELFnew"))
	stubRunningCommit(t, "aaaaaaa")
	exe := stubExecutable(t)

	result, err := (&Server{}).updateBruteFromRelease(context.Background(), false)
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if result.Status != "built" || result.OldCommit != "aaaaaaa" || result.NewCommit != "bbbbbbb" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if data, _ := os.ReadFile(exe); string(data) != "\x7fELFnew" {
		t.Fatalf("binary not replaced, got %q", data)
	}
}

func TestUpdateBruteFromReleaseUpToDate(t *testing.T) {
	stubReleaseServer(t, "aaaaaaaaaa", []byte("\x7fELFnew"))
	stubRunningCommit(t, "aaaaaaa")
	exe := stubExecutable(t)

	result, err := (&Server{}).updateBruteFromRelease(context.Background(), true)
	if err != nil || result.Status != "up_to_date" {
		t.Fatalf("unexpected result %+v, err %v", result, err)
	}
	if data, _ := os.ReadFile(exe); string(data) != "old" {
		t.Fatalf("binary must stay untouched, got %q", data)
	}
}

func TestUpdateBruteFromReleaseRejectsNonELF(t *testing.T) {
	stubReleaseServer(t, "bbbbbbbbbb", []byte("<html>not found</html>"))
	stubRunningCommit(t, "aaaaaaa")
	exe := stubExecutable(t)

	if _, err := (&Server{}).updateBruteFromRelease(context.Background(), true); err == nil {
		t.Fatal("expected error for non-ELF download")
	}
	if data, _ := os.ReadFile(exe); string(data) != "old" {
		t.Fatalf("binary must stay untouched, got %q", data)
	}
}

func TestUpdateBruteFromReleaseWindowsExe(t *testing.T) {
	stubReleaseServer(t, "bbbbbbbbbb", []byte("MZnew"))
	releaseGOOS, releaseGOARCH = "windows", "amd64"
	stubRunningCommit(t, "aaaaaaa")
	exe := stubExecutable(t)

	if releaseAssetName() != "brute-windows-amd64.exe" {
		t.Fatalf("asset: got %q", releaseAssetName())
	}
	if _, err := (&Server{}).updateBruteFromRelease(context.Background(), false); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if data, _ := os.ReadFile(exe); string(data) != "MZnew" {
		t.Fatalf("binary not replaced, got %q", data)
	}
	if data, _ := os.ReadFile(exe + ".old"); string(data) != "old" {
		t.Fatalf("previous binary must be kept as .old, got %q", data)
	}
}

func TestUpdateBruteFromReleaseWindowsRejectsELF(t *testing.T) {
	stubReleaseServer(t, "bbbbbbbbbb", []byte("\x7fELFnew"))
	releaseGOOS, releaseGOARCH = "windows", "amd64"
	stubRunningCommit(t, "aaaaaaa")
	exe := stubExecutable(t)

	if _, err := (&Server{}).updateBruteFromRelease(context.Background(), false); err == nil {
		t.Fatal("expected error for ELF download on windows")
	}
	if data, _ := os.ReadFile(exe); string(data) != "old" {
		t.Fatalf("binary must stay untouched, got %q", data)
	}
}

func TestSystemVersionReportsReleaseMode(t *testing.T) {
	stubReleaseServer(t, "cccccccccc", nil)
	t.Setenv("A2GENT_BRUTE_SOURCE_DIR", "")
	stubExecutable(t)
	stubRunInDir(t, &fakeGit{})
	t.Chdir(t.TempDir())
	rec := httptest.NewRecorder()
	(&Server{}).handleSystemVersion(rec, httptest.NewRequest(http.MethodGet, "/system/version", nil))
	var body systemVersionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.InstallMode != installModeRelease || body.LatestReleaseCommit != "ccccccc" {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}
