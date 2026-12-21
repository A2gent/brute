package cloudsync

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestBundleRoundTripSkipsSecretsAndKeepsUnrelatedFiles(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(source, "SKILL.md"), "v2", 0o644)
	writeFile(t, filepath.Join(source, "scripts/run.sh"), "#!/bin/sh", 0o755)
	writeFile(t, filepath.Join(source, ".env"), "TOKEN=secret", 0o600)
	writeFile(t, filepath.Join(source, ".git/config"), "x", 0o644)
	if err := os.Symlink("/etc/hosts", filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(target, "SKILL.md"), "v1", 0o644)
	writeFile(t, filepath.Join(target, "old.md"), "old", 0o644)
	writeFile(t, filepath.Join(target, ".env"), "LOCAL=1", 0o600)

	files, _, err := ReadDir(source)
	if err != nil || len(files) != 2 {
		t.Fatalf("files = %v, %v", files.paths(), err)
	}
	packed, err := Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	unpacked, err := Unpack(packed)
	if err != nil || unpacked.Hash() != files.Hash() {
		t.Fatalf("round trip failed: %v", err)
	}
	current, _, err := ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := Replace(target, current, unpacked); err != nil {
		t.Fatal(err)
	}
	if after, _, err := ReadDir(target); err != nil || after.Hash() != files.Hash() || !after["scripts/run.sh"].Executable {
		t.Fatalf("after = %v, %v", after.paths(), err)
	}
	if env, err := os.ReadFile(filepath.Join(target, ".env")); err != nil || string(env) != "LOCAL=1" {
		t.Fatalf("local .env = %q, %v", env, err)
	}
}

func TestReadDirReportsOversizedFolders(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "big.bin"), "", 0o644)
	if err := os.Truncate(filepath.Join(dir, "big.bin"), MaxRawBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, size, err := ReadDir(dir); !errors.Is(err, ErrTooLarge) || size != MaxRawBytes+1 {
		t.Fatalf("size = %d, err = %v", size, err)
	}
}

func TestUnpackRejectsUnsafeEntries(t *testing.T) {
	headers := []tar.Header{
		{Name: "../evil", Typeflag: tar.TypeReg},
		{Name: "/etc/passwd", Typeflag: tar.TypeReg},
		{Name: `a\..\b`, Typeflag: tar.TypeReg},
		{Name: "x/.git/hooks/pre-commit", Typeflag: tar.TypeReg},
		{Name: ".env", Typeflag: tar.TypeReg},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
	}
	for _, header := range headers {
		var raw bytes.Buffer
		gz := gzip.NewWriter(&raw)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		tw.Close()
		gz.Close()
		if _, err := Unpack(raw.Bytes()); err == nil {
			t.Errorf("entry %q was accepted", header.Name)
		}
	}
}

func TestReplaceDoesNotFollowSymlinksOutsideTheFolder(t *testing.T) {
	outside, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(target, "scripts")); err != nil {
		t.Fatal(err)
	}
	if err := Replace(target, nil, Files{"scripts/run.sh": {Data: []byte("x")}}); err == nil {
		t.Fatal("expected an error")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote outside: %v", entries)
	}
}

func TestCompare(t *testing.T) {
	tests := []struct{ local, cloud, base, want string }{
		{"a", "a", "", StateSynced},
		{"a", "", "a", StateLocalOnly},
		{"", "a", "a", StateCloudOnly},
		{"b", "a", "a", StateLocalChanged},
		{"a", "b", "a", StateCloudChanged},
		{"b", "c", "a", StateConflict},
		{"b", "c", "", StateConflict},
	}
	for _, tt := range tests {
		if got := Compare(tt.local, tt.cloud, tt.base); got != tt.want {
			t.Errorf("Compare(%q, %q, %q) = %s, want %s", tt.local, tt.cloud, tt.base, got, tt.want)
		}
	}
}

func TestBasesAreKeptPerAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloud-sync.json")
	first, err := LoadBases(path, "one")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Set("agent", "dev", "hash"); err != nil {
		t.Fatal(err)
	}
	again, _ := LoadBases(path, "one")
	other, _ := LoadBases(path, "two")
	if again.Get("agent", "dev") != "hash" || other.Get("agent", "dev") != "" {
		t.Fatalf("one = %q, two = %q", again.Get("agent", "dev"), other.Get("agent", "dev"))
	}
}
