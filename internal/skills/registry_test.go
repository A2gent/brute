package skills

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type archiveEntry struct {
	name    string
	content string
	mode    os.FileMode
}

func buildSkillArchive(t *testing.T, entries ...archiveEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(entry.mode)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(entry.name, "/") {
			continue
		}
		if _, err := file.Write([]byte(entry.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func newClawhubTestServer(t *testing.T, archive []byte) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/download" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		_, _ = w.Write(archive)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestInstallSkillSendsOwnerForAmbiguousSlug(t *testing.T) {
	archive := buildSkillArchive(t, archiveEntry{name: "SKILL.md", content: "# Vetter", mode: 0644})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slug, owner := r.URL.Query().Get("slug"), r.URL.Query().Get("ownerHandle")
		if slug != "skill-vetter" {
			t.Errorf("unexpected slug %q", slug)
		}
		switch owner {
		case "acme & co":
			_, _ = w.Write(archive)
		case "":
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, "Ambiguous skill slug %q", slug)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("Skill not found"))
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()

	for owner, want := range map[string]string{"": "Ambiguous skill slug", "nobody": "Skill not found"} {
		if _, err := InstallSkill(server.URL, "skill-vetter", owner, dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("owner %q: expected %q error, got %v", owner, want, err)
		}
		assertOnlyEntries(t, dir)
	}

	result, err := InstallSkill(server.URL, "skill-vetter", "acme & co", dir)
	if err != nil {
		t.Fatal(err)
	}
	path := result.Path
	if path != filepath.Join(dir, "skill-vetter") || !IsPackagedSkillManifest(dir, filepath.Join(path, "SKILL.md")) {
		t.Fatalf("installed skill is not discoverable: %s", path)
	}
	assertOnlyEntries(t, dir, "skill-vetter")
}

func TestInstallSkillExtractsNestedFiles(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkill(newClawhubTestServer(t, buildSkillArchive(t,
		archiveEntry{name: "SKILL.md", content: "# PDF"},
		archiveEntry{name: "scripts/", mode: os.ModeDir | 0500},
		archiveEntry{name: "scripts/run.sh", content: "echo", mode: os.ModeSetuid | 0777},
		archiveEntry{name: "fonts/a.ttf", content: "\x00\xff", mode: 0600},
	)), "pdf", "acme", dir)
	if err != nil {
		t.Fatal(err)
	}
	path := result.Path

	if content, err := os.ReadFile(filepath.Join(path, "fonts", "a.ttf")); err != nil || string(content) != "\x00\xff" {
		t.Fatalf("binary file missing: %q, %v", content, err)
	}
	if content, err := os.ReadFile(filepath.Join(path, "SKILL.md")); err != nil || string(content) != "# PDF" {
		t.Fatalf("manifest is not readable: %q, %v", content, err)
	}
	info, err := os.Stat(filepath.Join(path, "scripts", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSetuid != 0 || info.Mode().Perm()&0100 == 0 {
		t.Fatalf("unexpected script mode: %v", info.Mode())
	}
	assertOnlyEntries(t, dir, "pdf")
}

func TestInstallSkillRejectsUnsafeArchives(t *testing.T) {
	manifest := archiveEntry{name: "SKILL.md", content: "# PDF", mode: 0644}
	for name, test := range map[string]struct {
		archive []byte
		want    string
	}{
		"parent path":    {buildSkillArchive(t, manifest, archiveEntry{name: "../../escaped.txt", content: "x", mode: 0644}), "unsafe path"},
		"nested parent":  {buildSkillArchive(t, manifest, archiveEntry{name: "docs/../../../escaped.txt", content: "x", mode: 0644}), "unsafe path"},
		"parent folder":  {buildSkillArchive(t, manifest, archiveEntry{name: "../escaped/", mode: os.ModeDir | 0755}), "unsafe path"},
		"absolute path":  {buildSkillArchive(t, manifest, archiveEntry{name: "/escaped.txt", content: "x", mode: 0644}), "unsafe path"},
		"no manifest":    {buildSkillArchive(t, archiveEntry{name: "docs/SKILL.md", content: "x", mode: 0644}), "no SKILL.md"},
		"not an archive": {[]byte("<html>"), "failed to open ZIP"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "data", "skills")
			if _, err := InstallSkill(newClawhubTestServer(t, test.archive), "pdf", "acme", dir); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q error, got %v", test.want, err)
			}
			assertOnlyEntries(t, dir)
			assertOnlyEntries(t, filepath.Dir(dir), "skills")
			assertOnlyEntries(t, root, "data")
		})
	}
}

func TestInstallSkillRefusesWithoutDownloading(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("must not download: %s", r.URL)
	}))
	t.Cleanup(server.Close)

	for slug, want := range map[string]string{
		"agents":         "already exists",
		"aagent.db":      "already exists",
		"":               "invalid skill name",
		".":              "invalid skill name",
		"..":             "invalid skill name",
		"../agents":      "invalid skill name",
		"agents/nested":  "invalid skill name",
		`agents\nested`:  "invalid skill name",
		"/tmp/escaped":   "invalid skill name",
		".hidden":        "invalid skill name",
		"skill\n":        "invalid skill name",
		"skill name":     "invalid skill name",
		"skill?slug=pdf": "invalid skill name",
	} {
		t.Run(slug, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "agents"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "aagent.db"), []byte("data"), 0600); err != nil {
				t.Fatal(err)
			}

			if _, err := InstallSkill(server.URL, slug, "acme", dir); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %q error, got %v", want, err)
			}
			assertOnlyEntries(t, dir, "aagent.db", "agents")
			assertOnlyEntries(t, filepath.Join(dir, "agents"))
			if content, err := os.ReadFile(filepath.Join(dir, "aagent.db")); err != nil || string(content) != "data" {
				t.Fatalf("existing file changed: %q, %v", content, err)
			}
		})
	}
}
