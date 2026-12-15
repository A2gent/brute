package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindFilesTool_Execute(t *testing.T) {
	tempDir := t.TempDir()

	createTestFile(t, tempDir, "readme.md", "# README")
	createTestFile(t, tempDir, "docs/guide.md", "# Guide")
	createTestFile(t, tempDir, "src/main.go", "package main")
	createTestFile(t, tempDir, "src/utils.go", "package utils")
	createTestFile(t, tempDir, ".hidden/config.yml", "secret: value")

	tool := NewFindFilesTool(tempDir)

	t.Run("find all markdown files", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "*.md",
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "readme.md")
		assertNotContains(t, result.Output, "main.go")
	})

	t.Run("find go files recursively", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "**/*.go",
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "main.go")
		assertContains(t, result.Output, "utils.go")
		assertNotContains(t, result.Output, "readme.md")
	})

	t.Run("exclude patterns", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "**/*",
			"exclude": []string{"*.go"},
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "readme.md")
		assertNotContains(t, result.Output, "main.go")
	})

	t.Run("hidden files excluded by default", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "**/*",
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertNotContains(t, result.Output, ".hidden")
		assertNotContains(t, result.Output, "config.yml")
	})

	t.Run("show hidden files when requested", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern":     "**/*",
			"show_hidden": true,
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, ".hidden")
		assertContains(t, result.Output, "config.yml")
	})
}

func TestFindFilesTool_ResolvesSingleNestedGitProject(t *testing.T) {
	tempDir := t.TempDir()
	nestedRoot := filepath.Join(tempDir, "spareto")
	if err := os.MkdirAll(filepath.Join(nestedRoot, ".git"), 0755); err != nil {
		t.Fatalf("failed to create nested git dir: %v", err)
	}
	createTestFile(t, nestedRoot, "spec/services/clickstack/metrics_spec.rb", "RSpec.describe 'metrics'")

	tool := NewFindFilesTool(tempDir)
	result := executeTool(t, tool, map[string]interface{}{
		"path":    "spec",
		"pattern": "**/clickstack/*.rb",
	})

	assertSuccess(t, result)
	assertContains(t, result.Output, "services/clickstack/metrics_spec.rb")
}

func TestEditTool_ResolvesSingleNestedGitProject(t *testing.T) {
	tempDir := t.TempDir()
	nestedRoot := filepath.Join(tempDir, "spareto")
	if err := os.MkdirAll(filepath.Join(nestedRoot, ".git"), 0755); err != nil {
		t.Fatalf("failed to create nested git dir: %v", err)
	}
	createTestFile(t, nestedRoot, "config/initializers/opentelemetry.rb", "broken")

	tool := NewEditTool(tempDir)
	raw, _ := json.Marshal(map[string]interface{}{
		"path":       "config/initializers/opentelemetry.rb",
		"old_string": "broken",
		"new_string": "fixed",
	})
	result, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	assertSuccess(t, result)

	content, err := os.ReadFile(filepath.Join(nestedRoot, "config/initializers/opentelemetry.rb"))
	if err != nil {
		t.Fatalf("failed to read edited file: %v", err)
	}
	if string(content) != "fixed" {
		t.Fatalf("expected nested file to be edited, got %q", string(content))
	}
}

func TestFindFilesTool_Pagination(t *testing.T) {
	tempDir := t.TempDir()

	for i := 0; i < 10; i++ {
		name := filepath.Join("files", string('a'+byte(i))+".txt")
		createTestFile(t, tempDir, name, "content")
	}

	tool := NewFindFilesTool(tempDir)

	t.Run("paginate results", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern":   "files/*.txt",
			"page":      1,
			"page_size": 3,
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 1 of 4")
		assertContains(t, result.Output, "Use page=2 for next page")
	})

	t.Run("second page", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern":   "files/*.txt",
			"page":      2,
			"page_size": 3,
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 2 of 4")
	})

	t.Run("page beyond range", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern":   "files/*.txt",
			"page":      99,
			"page_size": 3,
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 99 does not exist")
	})
}

func TestFindFilesTool_EarlyStopIsSuccessful(t *testing.T) {
	tempDir := t.TempDir()
	for i := 0; i < 3; i++ {
		createTestFile(t, tempDir, filepath.Join("files", string('a'+byte(i))+".txt"), "content")
	}

	tool := NewFindFilesTool(tempDir)
	result := executeTool(t, tool, map[string]interface{}{
		"pattern":     "files/*.txt",
		"sort":        "none",
		"max_results": 1,
	})

	assertSuccess(t, result)
	assertContains(t, result.Output, "files/a.txt")
	assertNotContains(t, result.Output, "stop walk")
}

func createNumberedFiles(t *testing.T, baseDir, dir string, count int) {
	t.Helper()
	full := filepath.Join(baseDir, dir)
	if err := os.MkdirAll(full, 0755); err != nil {
		t.Fatalf("failed to create directory %s: %v", full, err)
	}
	for i := 0; i < count; i++ {
		name := filepath.Join(full, fmt.Sprintf("f%05d.txt", i))
		if err := os.WriteFile(name, []byte("x"), 0644); err != nil {
			t.Fatalf("failed to create file %s: %v", name, err)
		}
	}
}

func TestFindFilesTool_ExplicitMaxResultsDoesNotHideTotal(t *testing.T) {
	tempDir := t.TempDir()
	createNumberedFiles(t, tempDir, "assets", 250)
	createNumberedFiles(t, tempDir, "tools", 50)
	tool := NewFindFilesTool(tempDir)

	t.Run("max_results equal to page_size reports real total", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":     "**/*",
			"sort":        "path",
			"max_results": 100,
			"page_size":   100,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 1 of 3 (1-100 of 300 files)")
		assertContains(t, result.Output, "Use page=2 for next page")
		assertNotContains(t, result.Output, "showing all")
		assertNotContains(t, result.Output, "300+")
	})

	t.Run("page beyond max_results still works", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":     "**/*",
			"sort":        "path",
			"max_results": 100,
			"page_size":   100,
			"page":        2,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 2 of 3 (101-200 of 300 files)")
		assertNotContains(t, result.Output, "does not exist")
	})

	t.Run("small page_size with max_results", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":     "**/*",
			"max_results": 100,
			"page_size":   30,
			"page":        4,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 4 of 10 (91-120 of 300 files)")
		assertContains(t, result.Output, "Use page=5 for next page")
	})

	t.Run("max_results alone acts as page size", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":     "tools/*",
			"max_results": 20,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 1 of 3 (1-20 of 50 files)")
	})

	t.Run("broad pattern appends per-directory summary", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern": "**/*",
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Files per top-level directory: assets/ 250, tools/ 50")
		assertNotContains(t, result.Output, "partial")
	})

	t.Run("summary only on first page", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern": "**/*",
			"page":    2,
		})

		assertSuccess(t, result)
		assertNotContains(t, result.Output, "Files per top-level directory")
	})

	t.Run("sort none with unknown total uses plus", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":   "**/*",
			"sort":      "none",
			"page_size": 30,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 1 of 2+ (1-30 of 31+ files)")
		assertContains(t, result.Output, "Use page=2 for next page")
		assertNotContains(t, result.Output, "truncated")
	})

	t.Run("sort none on last page reports exact total", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":   "tools/*",
			"sort":      "none",
			"page_size": 30,
			"page":      2,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 2 of 2 (31-50 of 50 files)")
		assertNotContains(t, result.Output, "Use page=")
	})
}

func TestFindFilesTool_TruncatedAtMaxLimit(t *testing.T) {
	tempDir := t.TempDir()
	createNumberedFiles(t, tempDir, "assets", maxFindFilesLimit+5)
	tool := NewFindFilesTool(tempDir)

	t.Run("first page reports truncation", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":   "**/*",
			"page_size": 100,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 1 of 20+ (1-100 of 2,000+ files)")
		assertContains(t, result.Output, "Use page=2 for next page")
		assertContains(t, result.Output, "Results truncated at 2,000 files; narrow pattern or path")
		assertContains(t, result.Output, "Files per top-level directory: assets/ 2,005")
		assertNotContains(t, result.Output, "partial")
		assertNotContains(t, result.Output, "showing all")
	})

	t.Run("last page has no next hint but keeps truncation note", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":   "**/*",
			"page_size": 100,
			"page":      20,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 20 of 20+ (1901-2000 of 2,000+ files)")
		assertNotContains(t, result.Output, "Use page=21")
		assertContains(t, result.Output, "Results truncated at 2,000 files")
	})

	t.Run("page beyond truncated range explains truncation", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":   "**/*",
			"page_size": 100,
			"page":      21,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "Page 21 does not exist. Total pages: 20")
		assertContains(t, result.Output, "Results truncated at 2,000 files")
		if !pipelineInvalidPage.MatchString(result.Output) {
			t.Errorf("pipelineInvalidPage should match %q", result.Output)
		}
	})
}

func TestFindFilesTool_PatternWithoutSlashMatchesAnyDepth(t *testing.T) {
	tempDir := t.TempDir()
	createTestFile(t, tempDir, "root.txt", "x")
	createTestFile(t, tempDir, "a/nested.txt", "x")
	createTestFile(t, tempDir, "a/b/c/deep.txt", "x")
	createTestFile(t, tempDir, "a/other.md", "x")
	createTestFile(t, tempDir, ".hidden/secret.txt", "x")
	tool := NewFindFilesTool(tempDir)

	result := executeTool(t, tool, map[string]interface{}{"pattern": "*.txt"})

	assertSuccess(t, result)
	assertContains(t, result.Output, "root.txt")
	assertContains(t, result.Output, "a/nested.txt")
	assertContains(t, result.Output, "a/b/c/deep.txt")
	assertNotContains(t, result.Output, "other.md")
	assertNotContains(t, result.Output, "secret.txt")
	assertContains(t, result.Output, "(showing all 3 files)")
}

func TestFindFilesTool_SlashPatternMissSuggestsRecursivePattern(t *testing.T) {
	tempDir := t.TempDir()
	createTestFile(t, tempDir, "project/docs/guide/intro.md", "x")
	tool := NewFindFilesTool(tempDir)

	result := executeTool(t, tool, map[string]interface{}{"pattern": "docs/*.md"})

	assertSuccess(t, result)
	assertContains(t, result.Output, "No files found\n\nHint:")
	assertContains(t, result.Output, "did you mean **/docs/**/*.md?")
	if paths := relevanceSearchPaths(result.Output); len(paths) != 0 {
		t.Errorf("relevanceSearchPaths should treat hinted empty output as empty, got %v", paths)
	}

	result = executeTool(t, tool, map[string]interface{}{"pattern": "*.missing"})
	assertSuccess(t, result)
	if result.Output != "No files found" {
		t.Errorf("expected plain empty output for pattern without slash, got %q", result.Output)
	}
}

func TestSuggestRecursiveFindFilesPattern(t *testing.T) {
	cases := map[string]string{
		"docs/*.md":      "**/docs/**/*.md",
		"./src/*.go":     "**/src/**/*.go",
		"**/docs/*.md":   "**/docs/**/*.md",
		"src/**/*.go":    "**/src/**/*.go",
		"**/src/**/*.go": "",
		"*.md":           "",
		"docs/":          "",
	}
	for in, want := range cases {
		if got := suggestRecursiveFindFilesPattern(in); got != want {
			t.Errorf("suggestRecursiveFindFilesPattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindFilesTool_SummaryCoversDirsAfterTruncation(t *testing.T) {
	tempDir := t.TempDir()
	createNumberedFiles(t, tempDir, "assets", maxFindFilesLimit+5)
	createNumberedFiles(t, tempDir, "tools", 12)
	createNumberedFiles(t, tempDir, "zeta/deep", 7)
	createNumberedFiles(t, tempDir, "node_modules", 30)
	createNumberedFiles(t, tempDir, ".cache-like", 30)
	createNumberedFiles(t, tempDir, "skipme", 30)
	createTestFile(t, tempDir, "readme.md", "x")
	tool := NewFindFilesTool(tempDir)

	result := executeTool(t, tool, map[string]interface{}{
		"pattern": "**/*",
		"exclude": []string{"skipme"},
	})

	assertSuccess(t, result)
	assertContains(t, result.Output, "Results truncated at 2,000 files")
	assertContains(t, result.Output, "Files per top-level directory: assets/ 2,005, tools/ 12, zeta/ 7, ./ 1")
	assertNotContains(t, result.Output, "node_modules/")
	assertNotContains(t, result.Output, ".cache-like/")
	assertNotContains(t, result.Output, "skipme/")
	assertNotContains(t, result.Output, "more dirs")
}

func TestSummarizeFindFilesByTopDir_CapsAndFoldsDirs(t *testing.T) {
	tempDir := t.TempDir()
	for i := 0; i < findFilesSummaryMaxDirs+3; i++ {
		createNumberedFiles(t, tempDir, fmt.Sprintf("d%02d", i), i+1)
	}

	summary := summarizeFindFilesByTopDir(context.Background(), tempDir, findFilesWalkFilter{useDefaultExcludes: true})

	assertContains(t, summary, "d17/ 18, d16/ 17")
	assertContains(t, summary, "+3 more dirs")
	assertNotContains(t, summary, "d00/")

	n, capped, err := countFindFilesUnder(context.Background(), tempDir, "d17", findFilesWalkFilter{}, 5)
	if err != nil || n != 5 || !capped {
		t.Errorf("countFindFilesUnder cap: got n=%d capped=%v err=%v", n, capped, err)
	}
}

func TestFormatFindFilesCount(t *testing.T) {
	cases := map[int]string{0: "0", 999: "999", 1000: "1,000", 2598: "2,598", 123456: "123,456", 1234567: "1,234,567"}
	for in, want := range cases {
		if got := formatFindFilesCount(in); got != want {
			t.Errorf("formatFindFilesCount(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFindFilesTool_DefaultExcludes(t *testing.T) {
	tempDir := t.TempDir()
	createTestFile(t, tempDir, "src/main.go", "package main")
	createTestFile(t, tempDir, "node_modules/pkg/index.js", "module.exports = true")
	createTestFile(t, tempDir, "dist/bundle.js", "bundle")

	tool := NewFindFilesTool(tempDir)

	t.Run("skips heavy directories by default", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern": "**/*",
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "src/main.go")
		assertNotContains(t, result.Output, "node_modules")
		assertNotContains(t, result.Output, "dist/bundle.js")
	})

	t.Run("can disable default excludes", func(t *testing.T) {
		result := executeTool(t, tool, map[string]interface{}{
			"pattern":              "**/*",
			"use_default_excludes": false,
		})

		assertSuccess(t, result)
		assertContains(t, result.Output, "node_modules/pkg/index.js")
		assertContains(t, result.Output, "dist/bundle.js")
	})
}

func TestFindFilesTool_Sorting(t *testing.T) {
	tempDir := t.TempDir()

	createTestFile(t, tempDir, "zebra.txt", "z")
	createTestFile(t, tempDir, "alpha.txt", "a")
	createTestFile(t, tempDir, "mike.txt", "m")

	tool := NewFindFilesTool(tempDir)

	t.Run("sort by path", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "*.txt",
			"sort":    "path",
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		lines := strings.Split(strings.TrimSpace(result.Output), "\n")
		if len(lines) >= 3 {
			if !strings.Contains(lines[0], "alpha.txt") {
				t.Errorf("expected alpha.txt first when sorted by path, got: %s", lines[0])
			}
		}
	})
}

func TestFindFilesTool_InvalidParams(t *testing.T) {
	tempDir := t.TempDir()
	tool := NewFindFilesTool(tempDir)

	t.Run("invalid sort parameter", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "*",
			"sort":    "invalid",
		}
		result := executeTool(t, tool, params)

		if result.Success {
			t.Error("expected failure for invalid sort parameter")
		}
		assertContains(t, result.Error, "sort must be one of")
	})
}

func TestFindFilesTool_EmptyResults(t *testing.T) {
	tempDir := t.TempDir()
	tool := NewFindFilesTool(tempDir)

	t.Run("no matching files", func(t *testing.T) {
		params := map[string]interface{}{
			"pattern": "*.nonexistent",
		}
		result := executeTool(t, tool, params)

		assertSuccess(t, result)
		assertContains(t, result.Output, "No files found")
	})
}

func createTestFile(t *testing.T, baseDir, relPath, content string) {
	t.Helper()
	fullPath := filepath.Join(baseDir, relPath)
	dir := filepath.Dir(fullPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("failed to create directory %s: %v", dir, err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to create file %s: %v", fullPath, err)
	}
}

func executeTool(t *testing.T, tool *FindFilesTool, params map[string]interface{}) *Result {
	t.Helper()
	jsonParams, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("failed to marshal params: %v", err)
	}
	result, err := tool.Execute(context.Background(), jsonParams)
	if err != nil {
		t.Fatalf("tool execution failed: %v", err)
	}
	return result
}

func assertSuccess(t *testing.T, result *Result) {
	t.Helper()
	if !result.Success {
		t.Errorf("expected success, got error: %s", result.Error)
	}
}

func assertContains(t *testing.T, s, substr string) {
	t.Helper()
	if !strings.Contains(s, substr) {
		t.Errorf("expected %q to contain %q", s, substr)
	}
}

func assertNotContains(t *testing.T, s, substr string) {
	t.Helper()
	if strings.Contains(s, substr) {
		t.Errorf("expected %q to NOT contain %q", s, substr)
	}
}
