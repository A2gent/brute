package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSumGitNumstatSkipsBinaryAndMalformedLines(t *testing.T) {
	output := strings.Join([]string{
		"3\t1\tsrc/app.go",
		"-\t-\tlogo.png",
		"warning: CRLF will be replaced by LF",
		"2\t0\t\"with\\ttab.txt\"",
		"0\t4\tsrc/{old.go => new.go}",
		"",
	}, "\n")

	additions, deletions := sumGitNumstat(output)
	if additions != 5 || deletions != 5 {
		t.Fatalf("totals = +%d -%d, want +5 -5", additions, deletions)
	}
}

func TestCountTextFileLines(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		want    int
	}{
		"empty":                    {content: "", want: 0},
		"trailing newline":         {content: "a\nb\n", want: 2},
		"no trailing newline":      {content: "a\nb", want: 2},
		"binary":                   {content: "a\n\x00b\n", want: 0},
		"larger than buffer":       {content: strings.Repeat("line\n", 50000) + "end", want: 50001},
		"exactly one buffer":       {content: strings.Repeat("a", 64*1024-1) + "\n", want: 1},
		"unterminated full buffer": {content: strings.Repeat("a", 64*1024), want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeGitTestFile(t, dir, "file", tc.content)
			if got := countTextFileLines(filepath.Join(dir, "file")); got != tc.want {
				t.Fatalf("lines = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHandleProjectGitStatusLineTotals(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary is not available")
	}

	for name, tc := range map[string]struct {
		setup         func(t *testing.T, repoDir string)
		wantAdditions int
		wantDeletions int
	}{
		"clean": {
			setup: func(t *testing.T, repoDir string) {
				initMindGitTestRepo(t, repoDir)
			},
		},
		"staged unstaged deleted and untracked": {
			setup: func(t *testing.T, repoDir string) {
				initMindGitTestRepo(t, repoDir)
				writeGitTestFile(t, repoDir, "gone.txt", "one\ntwo\n")
				writeGitTestFile(t, repoDir, ".gitignore", "ignored.txt\n")
				runGitForMindTest(t, repoDir, "add", ".")
				runGitForMindTest(t, repoDir, "-c", "commit.gpgsign=false", "commit", "-m", "fixtures")

				writeGitTestFile(t, repoDir, "README.md", "initial\nstaged\n")
				runGitForMindTest(t, repoDir, "add", "README.md")
				writeGitTestFile(t, repoDir, "README.md", "initial\nstaged\nunstaged\n")
				if err := os.Remove(filepath.Join(repoDir, "gone.txt")); err != nil {
					t.Fatalf("failed to remove file: %v", err)
				}
				if err := os.MkdirAll(filepath.Join(repoDir, "new dir", "deep"), 0o755); err != nil {
					t.Fatalf("failed to create directory: %v", err)
				}
				writeGitTestFile(t, repoDir, "new dir/deep/файл.txt", "a\nb\nc")
				writeGitTestFile(t, repoDir, "ignored.txt", "x\ny\n")
			},
			wantAdditions: 5,
			wantDeletions: 2,
		},
		"binary files": {
			setup: func(t *testing.T, repoDir string) {
				initMindGitTestRepo(t, repoDir)
				writeGitTestFile(t, repoDir, "tracked.bin", "\x00\n\n")
				runGitForMindTest(t, repoDir, "add", ".")
				runGitForMindTest(t, repoDir, "-c", "commit.gpgsign=false", "commit", "-m", "binary")
				writeGitTestFile(t, repoDir, "tracked.bin", "\x00\n\n\n\n")
				writeGitTestFile(t, repoDir, "untracked.bin", "\x00\n\n\n")
			},
		},
		"no HEAD": {
			setup: func(t *testing.T, repoDir string) {
				runGitForMindTest(t, repoDir, "init")
				writeGitTestFile(t, repoDir, "staged.txt", "one\ntwo\n")
				runGitForMindTest(t, repoDir, "add", "staged.txt")
				writeGitTestFile(t, repoDir, "untracked.txt", "three\n")
			},
			wantAdditions: 3,
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, projectID, repoDir := newProjectFileTestServer(t)
			tc.setup(t, repoDir)

			req := httptest.NewRequest(http.MethodGet, "/projects/git/status?projectID="+url.QueryEscape(projectID), nil)
			rec := httptest.NewRecorder()
			server.router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected OK for git status, got %d: %s", rec.Code, rec.Body.String())
			}

			var response ProjectGitStatusResponse
			if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
				t.Fatalf("failed to decode response: %v", err)
			}
			if response.Additions != tc.wantAdditions || response.Deletions != tc.wantDeletions {
				t.Fatalf("totals = +%d -%d, want +%d -%d", response.Additions, response.Deletions, tc.wantAdditions, tc.wantDeletions)
			}
		})
	}
}
