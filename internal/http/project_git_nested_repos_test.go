package http

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFindNestedGitRepos(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{
		"api/.git",
		"api/sub/.git",
		"apps/web/.git",
		"node_modules/pkg/.git",
		".hidden/repo/.git",
		"a/b/c/d/.git",
		"plain/src",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got := findNestedGitRepos(root)
	want := []ProjectGitNestedRepo{
		{Path: "api", Name: "api"},
		{Path: "apps/web", Name: "web"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findNestedGitRepos() = %#v, want %#v", got, want)
	}
}
