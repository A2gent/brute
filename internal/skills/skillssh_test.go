package skills

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newSkillsShTestClient(t *testing.T, responses map[string]string) *SkillsShClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := responses[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return NewSkillsShClient(server.URL)
}

func assertOnlyEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected folder contents: got %v, want %v", got, want)
	}
}

func TestSkillsShListKeepsOnlyInstallableSkills(t *testing.T) {
	client := newSkillsShTestClient(t, map[string]string{
		"/api/skills/all-time/0": `{"skills":[
			{"source":"open.feishu.cn","skillId":"lark-doc","name":"lark-doc","installs":9},
			{"source":"localhost","skillId":"two-segments","name":"two-segments","installs":9},
			{"source":"acme/tools","skillId":"pdf","name":"pdf","installs":8},
			{"source":"acme/tools","skillId":"csv","name":"csv","installs":7}]}`,
		"/api/skills/trending/0": `{"skills":[{"source":"acme/tools","skillId":"hot","name":"hot","installs":1}]}`,
	})

	popular, err := client.List("installsCurrent", 1)
	if err != nil || len(popular) != 1 || popular[0].ID() != "acme/tools/pdf" {
		t.Fatalf("unexpected popular skills: %v, %v", popular, err)
	}
	trending, err := client.List("trending", 20)
	if err != nil || len(trending) != 1 || trending[0].SkillID != "hot" {
		t.Fatalf("unexpected trending skills: %v, %v", trending, err)
	}
}

func TestSkillsShSearchSendsQueryAndReportsErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "c++ pdf" || r.URL.Query().Get("limit") != "5" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"Query must be at least 2 characters"}`))
			return
		}
		_, _ = w.Write([]byte(`{"skills":[{"source":"acme/tools","skillId":"pdf","name":"pdf","installs":8}]}`))
	}))
	t.Cleanup(server.Close)
	client := NewSkillsShClient(server.URL)

	found, err := client.Search("c++ pdf", 5)
	if err != nil || len(found) != 1 || found[0].Installs != 8 {
		t.Fatalf("unexpected search result: %v, %v", found, err)
	}
	if _, err := client.Search("a", 5); err == nil || !strings.Contains(err.Error(), "at least 2 characters") {
		t.Fatalf("expected upstream message, got %v", err)
	}
}

func fakeClone(t *testing.T, files map[string]string) func(string, string) error {
	return func(repositoryURL, folder string) error {
		if repositoryURL != "https://github.com/acme/tools" {
			t.Errorf("unexpected repository: %s", repositoryURL)
		}
		for path, content := range files {
			fullPath := filepath.Join(folder, path)
			if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestInstallSkillsShCopiesWholeSkillFolder(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkillsSh("acme/tools/pdf", dir, fakeClone(t, map[string]string{
		".git/config":                         "x",
		"README.md":                           "x",
		".claude/plugins/skills/pdf/SKILL.md": "---\nname: pdf\n---\ncopy",
		"skills/pdf/SKILL.md":                 "---\nname: other\n---\nfolder match only",
		"skills/reader/SKILL.md":              "---\nname: pdf\nmetadata:\n  nested: [1]\n---\nbody",
		"skills/reader/fonts/a.ttf":           "\x00\xff",
	}))
	if err != nil {
		t.Fatal(err)
	}
	path := result.Path
	if path != filepath.Join(dir, "pdf") || !IsPackagedSkillManifest(dir, filepath.Join(path, "SKILL.md")) {
		t.Fatalf("installed skill is not discoverable: %s", path)
	}
	if content, err := os.ReadFile(filepath.Join(path, "fonts", "a.ttf")); err != nil || string(content) != "\x00\xff" {
		t.Fatalf("binary file missing: %q, %v", content, err)
	}
	assertOnlyEntries(t, dir, "pdf")
}

func TestInstallSkillsShFallsBackToFolderName(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallSkillsSh("acme/tools/pdf", dir, fakeClone(t, map[string]string{"pdf/SKILL.md": "# Reader"})); err != nil {
		t.Fatal(err)
	}
	assertOnlyEntries(t, dir, "pdf")
}

func TestInstallSkillsShPrefersGenericCopy(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkillsSh("acme/tools/pdf", dir, fakeClone(t, map[string]string{
		".pi/skills/pdf/SKILL.md":     "---\nname: pdf\n---\npi",
		".agents/skills/pdf/SKILL.md": "---\nname: pdf\n---\ngeneric",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(filepath.Join(result.Path, "SKILL.md")); !strings.Contains(string(content), "generic") {
		t.Fatalf("installed an agent-specific copy: %q", content)
	}
}

func TestInstallSkillsShRejectsLFSPointers(t *testing.T) {
	dir := t.TempDir()
	_, err := InstallSkillsSh("acme/tools/pdf", dir, fakeClone(t, map[string]string{
		"skills/pdf/SKILL.md":  "---\nname: pdf\n---\n",
		"skills/pdf/music.mp3": "version https://git-lfs.github.com/spec/v1\noid sha256:1\nsize 9\n",
	}))
	if err == nil || !strings.Contains(err.Error(), "Git LFS") {
		t.Fatalf("expected a Git LFS error, got %v", err)
	}
	assertOnlyEntries(t, dir)
}

func TestInstallSkillsShNeverTouchesExistingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	_, err := InstallSkillsSh("acme/tools/agents", dir, func(string, string) error {
		t.Error("must not clone")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected already exists error, got %v", err)
	}
	assertOnlyEntries(t, filepath.Join(dir, "agents"))
}

func TestInstallSkillsShFailuresLeaveNothingBehind(t *testing.T) {
	clone := fakeClone(t, map[string]string{"skills/pdf/SKILL.md/x": "x", "README.md": "x"})
	for id, want := range map[string]string{
		"acme/tools/pdf":   "no longer exists",
		"acme/tools/..":    "invalid skills.sh skill id",
		"lark.cn/lark-doc": "invalid skills.sh skill id",
	} {
		t.Run(id, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := InstallSkillsSh(id, dir, clone); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %q error, got %v", want, err)
			}
			assertOnlyEntries(t, dir)
		})
	}
}
