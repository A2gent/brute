package datacleanup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeAged(t *testing.T, path string, age time.Duration, now time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := now.Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestPruneOlderThanRemovesOldFilesAndEmptyDirs(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	day := 24 * time.Hour
	oldClip := filepath.Join(root, "speech-clips", "a.audio")
	freshClip := filepath.Join(root, "speech-clips", "b.audio")
	oldNested := filepath.Join(root, "sessions", "s1", "images", "x.png")
	writeAged(t, oldClip, 40*day, now)
	writeAged(t, freshClip, 5*day, now)
	writeAged(t, oldNested, 40*day, now)
	for _, dir := range []string{filepath.Join(root, "sessions", "s1", "images"), filepath.Join(root, "sessions", "s1"), filepath.Join(root, "sessions")} {
		if err := os.Chtimes(dir, now.Add(-40*day), now.Add(-40*day)); err != nil {
			t.Fatal(err)
		}
	}

	deleted, freed := PruneOlderThan(root, 30*day, now)

	if deleted != 2 || freed != 8 {
		t.Fatalf("deleted=%d freed=%d, want 2 and 8", deleted, freed)
	}
	if _, err := os.Stat(oldClip); !os.IsNotExist(err) {
		t.Fatalf("old clip should be removed, err=%v", err)
	}
	if _, err := os.Stat(freshClip); err != nil {
		t.Fatalf("fresh clip should be kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("empty session dirs should be removed")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("root must be kept: %v", err)
	}
}

func TestPruneOlderThanSkipsActiveAndDisabled(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	active := filepath.Join(root, "logs", "aagent.log")
	writeAged(t, active, time.Minute, now)
	writeAged(t, filepath.Join(root, "logs", "old.log"), 90*24*time.Hour, now)

	if deleted, _ := PruneOlderThan(root, 0, now); deleted != 0 {
		t.Fatalf("maxAge 0 must disable cleanup, deleted %d", deleted)
	}
	if deleted, _ := PruneOlderThan(root, time.Second, now); deleted != 1 {
		t.Fatalf("only the old file should be deleted, deleted %d", deleted)
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("recently written file must be kept: %v", err)
	}
}

func TestPruneOlderThanKeepsRecentEmptyDirsAndSymlinkTargets(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	now := time.Now()
	day := 24 * time.Hour
	outsideFile := filepath.Join(outside, "keep.audio")
	writeAged(t, outsideFile, 60*day, now)
	if err := os.Symlink(outsideFile, filepath.Join(root, "link.audio")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	freshDir := filepath.Join(root, "generated", "new")
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatal(err)
	}

	PruneOlderThan(root, 30*day, now)

	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("symlink target outside root must be kept: %v", err)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatalf("recently created empty dir must be kept: %v", err)
	}
}
