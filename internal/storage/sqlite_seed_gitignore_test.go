package storage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSoulGitignoreStagesOnlyAuthoredFiles(t *testing.T) {
	root := t.TempDir()
	gitignorePath := filepath.Join(root, ".gitignore")
	if err := os.WriteFile(gitignorePath, []byte("custom/\n"+soulGitignoreLegacyBlock), 0o644); err != nil {
		t.Fatal(err)
	}
	store := &SQLiteStore{dataPath: root}
	for range 2 {
		if err := store.ensureSoulProjectDefaults(); err != nil {
			t.Fatal(err)
		}
	}
	content, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatal(err)
	}
	if want := "custom/\n" + soulGitignoreManagedBlock; string(content) != want {
		t.Fatalf("unexpected .gitignore:\n%s", content)
	}

	for _, name := range []string{
		"agents/qa/agent.yaml", "skills/tdd/SKILL.md", "playbook.md",
		"aagent.db", "config.json", "config.json.bak-old", "website-credentials/key",
		"sessions/one.json", "backups/agents/agent.yaml", "agents/qa/.env", "agents/qa/aagent.db",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "GIT_") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "--quiet")
	git("add", "--all")
	staged := strings.Fields(git("ls-files"))
	want := ".gitignore agents/qa/agent.yaml playbook.md skills/tdd/SKILL.md"
	if got := strings.Join(staged, " "); got != want {
		t.Fatalf("staged %q, want %q", got, want)
	}
}
