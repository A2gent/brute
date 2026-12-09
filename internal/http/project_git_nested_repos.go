package http

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	nestedGitReposMaxDepth = 3
	nestedGitReposMaxCount = 50
)

var nestedGitReposSkipDirs = map[string]bool{
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
}

type ProjectGitNestedRepo struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// findNestedGitRepos lists repositories below a non-git folder so the UI can offer them instead of git init.
func findNestedGitRepos(root string) []ProjectGitNestedRepo {
	repos := []ProjectGitNestedRepo{}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > nestedGitReposMaxDepth || len(repos) >= nestedGitReposMaxCount {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || strings.HasPrefix(name, ".") || nestedGitReposSkipDirs[name] {
				continue
			}
			child := filepath.Join(dir, name)
			if projectHasGitMetadata(child) {
				rel, err := filepath.Rel(root, child)
				if err != nil {
					continue
				}
				repos = append(repos, ProjectGitNestedRepo{Path: filepath.ToSlash(rel), Name: name})
				if len(repos) >= nestedGitReposMaxCount {
					return
				}
				continue
			}
			walk(child, depth+1)
		}
	}
	walk(root, 1)
	sort.Slice(repos, func(i, j int) bool { return repos[i].Path < repos[j].Path })
	return repos
}
