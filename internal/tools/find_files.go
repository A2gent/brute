package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

const (
	maxFindFilesLimit           = 2000
	defaultFindFilesPageSize    = 30
	maxFindFilesPageSize        = 100
	findFilesSummaryThreshold   = 200
	findFilesSummaryMaxDirs     = 15
	findFilesSummaryDirCap      = 10000
	findFilesSummaryBudget      = 100000
	findFilesRootSummaryDirName = "./"
)

var errStopWalk = errors.New("stop walk")

var defaultPrunedDirs = map[string]struct{}{
	".cache":       {},
	".git":         {},
	".hg":          {},
	".next":        {},
	".nuxt":        {},
	".svn":         {},
	"build":        {},
	"coverage":     {},
	"dist":         {},
	"node_modules": {},
	"target":       {},
	"vendor":       {},
}

// FindFilesTool finds files with include/exclude filters.
type FindFilesTool struct {
	workDir string
}

// FindFilesParams defines parameters for the find_files tool.
type FindFilesParams struct {
	Path               string   `json:"path,omitempty"`
	Pattern            string   `json:"pattern,omitempty"`
	Exclude            []string `json:"exclude,omitempty"`
	MaxResults         int      `json:"max_results,omitempty"`
	Sort               string   `json:"sort,omitempty"`        // none|path|mtime
	Page               int      `json:"page,omitempty"`        // page number (1-based, default: 1)
	PageSize           int      `json:"page_size,omitempty"`   // items per page (default: 30)
	ShowHidden         bool     `json:"show_hidden,omitempty"` // include hidden files/folders (default: false)
	UseDefaultExcludes *bool    `json:"use_default_excludes,omitempty"`
}

type fileSearchResult struct {
	path    string
	modTime int64
}

// NewFindFilesTool creates a new find_files tool.
func NewFindFilesTool(workDir string) *FindFilesTool {
	return &FindFilesTool{workDir: workDir}
}

func (t *FindFilesTool) Name() string {
	return "find_files"
}

func (t *FindFilesTool) Description() string {
	return `Find files with glob patterns and exclude filters.
Patterns without / match file names at any depth.
Paginate with page/page_size (30 files per page by default); the footer reports the total file count.
Scans at most 2000 files; narrow pattern or path when results are truncated. Hides hidden files by default.
Optimized for precise file discovery with compact output.
Use this before grep/read/edit to minimize context usage.`
}

func (t *FindFilesTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"path": map[string]interface{}{
				"type":        "string",
				"description": "Base directory to search in (optional, defaults to working directory)",
			},
			"pattern": map[string]interface{}{
				"type":        "string",
				"description": "Include glob pattern (default: '**/*')",
			},
			"exclude": map[string]interface{}{
				"type":        "array",
				"description": "Exclude glob patterns matched against relative paths",
				"items": map[string]interface{}{
					"type": "string",
				},
			},
			"sort": map[string]interface{}{
				"type":        "string",
				"description": "Sort mode: none, path, or mtime (default: path)",
				"enum":        []string{"none", "path", "mtime"},
			},
			"page": map[string]interface{}{
				"type":        "integer",
				"description": "Page number for pagination (1-based, default: 1)",
				"minimum":     1,
			},
			"page_size": map[string]interface{}{
				"type":        "integer",
				"description": "Number of results per page (default: 30, max: 100)",
				"minimum":     1,
				"maximum":     100,
			},
			"show_hidden": map[string]interface{}{
				"type":        "boolean",
				"description": "Include hidden files and folders (default: false)",
			},
			"use_default_excludes": map[string]interface{}{
				"type":        "boolean",
				"description": "Skip common heavy folders such as .git, node_modules, dist, build, and vendor (default: true)",
			},
		},
	}
}

func (t *FindFilesTool) Execute(ctx context.Context, params json.RawMessage) (*Result, error) {
	var p FindFilesParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}

	basePath := resolveToolPath(t.workDir, p.Path)

	pattern := p.Pattern
	if strings.TrimSpace(pattern) == "" {
		pattern = "**/*"
	}

	// Handle pagination parameters
	page := p.Page
	if page <= 0 {
		page = 1
	}

	pageSize := p.PageSize
	if pageSize <= 0 && p.MaxResults > 0 {
		pageSize = p.MaxResults
	}
	if pageSize <= 0 {
		pageSize = defaultFindFilesPageSize
	}
	if pageSize > maxFindFilesPageSize {
		pageSize = maxFindFilesPageSize
	}

	sortMode := strings.ToLower(strings.TrimSpace(p.Sort))
	if sortMode == "" {
		sortMode = "path"
	}
	if sortMode != "none" && sortMode != "path" && sortMode != "mtime" {
		return &Result{Success: false, Error: "sort must be one of: none, path, mtime"}, nil
	}

	limit := maxFindFilesLimit
	if sortMode == "none" && page*pageSize < limit {
		limit = page * pageSize
	}

	useDefaultExcludes := true
	if p.UseDefaultExcludes != nil {
		useDefaultExcludes = *p.UseDefaultExcludes
	}

	results, _, err := collectFileMatches(ctx, basePath, pattern, p.Exclude, p.ShowHidden, useDefaultExcludes, limit+1)
	if err != nil {
		return nil, err
	}

	hasMore := len(results) > limit
	if hasMore {
		results = results[:limit]
	}
	truncated := hasMore && limit == maxFindFilesLimit

	sortFileResults(results, sortMode)

	if len(results) == 0 {
		output := "No files found"
		if suggestion := suggestRecursiveFindFilesPattern(pattern); suggestion != "" {
			output += fmt.Sprintf("\n\nHint: patterns with / match from the search root; did you mean %s?", suggestion)
		}
		return &Result{Success: true, Output: output}, nil
	}

	totalResults := len(results)
	totalPages := (totalResults + pageSize - 1) / pageSize
	truncatedNote := fmt.Sprintf("Results truncated at %s files; narrow pattern or path to see the rest.", formatFindFilesCount(maxFindFilesLimit))

	if page > totalPages {
		output := fmt.Sprintf("Page %d does not exist. Total pages: %d", page, totalPages)
		if truncated {
			output += "\n" + truncatedNote
		}
		return &Result{Success: true, Output: output}, nil
	}

	startIdx := (page - 1) * pageSize
	endIdx := startIdx + pageSize
	if endIdx > totalResults {
		endIdx = totalResults
	}

	lines := make([]string, 0, endIdx-startIdx)
	for _, r := range results[startIdx:endIdx] {
		lines = append(lines, r.path)
	}

	output := strings.Join(lines, "\n") + "\n\n"

	switch {
	case truncated:
		output += fmt.Sprintf("Page %d of %d+ (%d-%d of %s+ files)", page, totalPages, startIdx+1, endIdx, formatFindFilesCount(totalResults))
	case hasMore:
		minTotal := totalResults + 1
		minPages := (minTotal + pageSize - 1) / pageSize
		output += fmt.Sprintf("Page %d of %d+ (%d-%d of %s+ files)", page, minPages, startIdx+1, endIdx, formatFindFilesCount(minTotal))
	case totalPages > 1:
		output += fmt.Sprintf("Page %d of %d (%d-%d of %s files)", page, totalPages, startIdx+1, endIdx, formatFindFilesCount(totalResults))
	default:
		output += fmt.Sprintf("(showing all %s files)", formatFindFilesCount(totalResults))
	}
	if page < totalPages || (hasMore && !truncated) {
		output += fmt.Sprintf("\nUse page=%d for next page", page+1)
	}
	if truncated {
		output += "\n" + truncatedNote
	}

	if page == 1 && totalResults > findFilesSummaryThreshold && isBroadFindFilesPattern(pattern) {
		filter := findFilesWalkFilter{exclude: p.Exclude, showHidden: p.ShowHidden, useDefaultExcludes: useDefaultExcludes}
		if summary := summarizeFindFilesByTopDir(ctx, basePath, filter); summary != "" {
			output += "\n\n" + summary
		}
	}

	return &Result{Success: true, Output: output}, nil
}

func isBroadFindFilesPattern(pattern string) bool {
	switch strings.TrimSpace(pattern) {
	case "*", "**", "**/*", "**/**", "**/**/*":
		return true
	}
	return false
}

func normalizeFindFilesPattern(pattern string) string {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	if !strings.Contains(pattern, "/") {
		return "**/" + pattern
	}
	return pattern
}

func suggestRecursiveFindFilesPattern(pattern string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	idx := strings.LastIndex(trimmed, "/")
	if idx <= 0 {
		return ""
	}
	dir, base := trimmed[:idx], trimmed[idx+1:]
	if base == "" {
		return ""
	}
	if !strings.HasPrefix(dir, "**") {
		dir = "**/" + dir
	}
	if !strings.HasSuffix(dir, "**") {
		dir += "/**"
	}
	suggestion := dir + "/" + base
	if suggestion == trimmed {
		return ""
	}
	return suggestion
}

type findFilesWalkFilter struct {
	exclude            []string
	showHidden         bool
	useDefaultExcludes bool
}

func (f findFilesWalkFilter) skipDir(rel string) bool {
	if f.useDefaultExcludes && isDefaultPrunedDir(rel) {
		return true
	}
	if !f.showHidden && isHiddenPath(rel) {
		return true
	}
	return isExcluded(rel, f.exclude)
}

func (f findFilesWalkFilter) skipFile(rel string) bool {
	if !f.showHidden && isHiddenPath(rel) {
		return true
	}
	return isExcluded(rel, f.exclude)
}

type findFilesDirCount struct {
	name   string
	count  int
	capped bool
}

func summarizeFindFilesByTopDir(ctx context.Context, basePath string, filter findFilesWalkFilter) string {
	entries, err := os.ReadDir(basePath)
	if err != nil {
		return ""
	}

	budget := findFilesSummaryBudget
	rootFiles := 0
	uncounted := 0
	counts := make([]findFilesDirCount, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			if !filter.skipFile(name) {
				rootFiles++
			}
			continue
		}
		if filter.skipDir(name) {
			continue
		}
		if budget <= 0 {
			uncounted++
			continue
		}
		limit := min(findFilesSummaryDirCap, budget)
		n, capped, err := countFindFilesUnder(ctx, basePath, name, filter, limit)
		if err != nil {
			return ""
		}
		budget -= n
		if n > 0 {
			counts = append(counts, findFilesDirCount{name: name + "/", count: n, capped: capped})
		}
	}
	if rootFiles > 0 {
		counts = append(counts, findFilesDirCount{name: findFilesRootSummaryDirName, count: rootFiles})
	}
	if len(counts) == 0 {
		return ""
	}

	sort.Slice(counts, func(i, j int) bool {
		if counts[i].count != counts[j].count {
			return counts[i].count > counts[j].count
		}
		return counts[i].name < counts[j].name
	})

	parts := make([]string, 0, findFilesSummaryMaxDirs+1)
	for i, c := range counts {
		if i == findFilesSummaryMaxDirs {
			break
		}
		label := formatFindFilesCount(c.count)
		if c.capped {
			label += "+"
		}
		parts = append(parts, c.name+" "+label)
	}
	if more := len(counts) - len(parts) + uncounted; more > 0 {
		parts = append(parts, fmt.Sprintf("+%d more dirs", more))
	}
	return "Files per top-level directory: " + strings.Join(parts, ", ")
}

func countFindFilesUnder(ctx context.Context, basePath, dir string, filter findFilesWalkFilter, limit int) (int, bool, error) {
	count := 0
	capped := false
	err := filepath.WalkDir(filepath.Join(basePath, dir), func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(basePath, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if relSlash != dir && filter.skipDir(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}
		if filter.skipFile(relSlash) {
			return nil
		}
		if count >= limit {
			capped = true
			return errStopWalk
		}
		count++
		return nil
	})
	if err != nil && !errors.Is(err, errStopWalk) {
		return count, capped, err
	}
	return count, capped, nil
}

func formatFindFilesCount(n int) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	lead := len(s) % 3
	if lead > 0 {
		b.WriteString(s[:lead])
	}
	for i := lead; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func resolveToolPath(workDir, path string) string {
	if path == "" {
		return workDir
	}
	if filepath.IsAbs(path) {
		return path
	}
	primary := filepath.Join(workDir, path)
	if _, err := os.Stat(primary); err == nil {
		return primary
	}
	if nested := resolveNestedProjectPath(workDir, path); nested != "" {
		return nested
	}
	return primary
}

func resolveNestedProjectPath(workDir, relPath string) string {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return ""
	}
	matches := make([]string, 0, 1)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		root := filepath.Join(workDir, name)
		if info, err := os.Stat(filepath.Join(root, ".git")); err != nil || !info.IsDir() {
			continue
		}
		candidate := filepath.Join(root, relPath)
		if _, err := os.Stat(candidate); err == nil {
			matches = append(matches, candidate)
			continue
		}
		if parent := filepath.Dir(candidate); parent != "." && parent != candidate {
			if info, err := os.Stat(parent); err == nil && info.IsDir() {
				matches = append(matches, candidate)
			}
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return ""
}

func collectFileMatches(ctx context.Context, basePath, pattern string, exclude []string, showHidden bool, useDefaultExcludes bool, limit int) ([]fileSearchResult, int, error) {
	var results []fileSearchResult
	totalIncluded := 0
	filter := findFilesWalkFilter{exclude: exclude, showHidden: showHidden, useDefaultExcludes: useDefaultExcludes}
	matchPattern := normalizeFindFilesPattern(pattern)

	err := filepath.WalkDir(basePath, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}

		rel, err := filepath.Rel(basePath, path)
		if err != nil {
			rel = filepath.Base(path)
		}

		if rel == "." {
			return nil
		}

		relSlash := filepath.ToSlash(rel)

		if d.IsDir() {
			if filter.skipDir(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}

		if filter.skipFile(relSlash) {
			return nil
		}

		matched, _ := doublestar.PathMatch(matchPattern, relSlash)
		if !matched {
			return nil
		}

		totalIncluded++
		if limit <= 0 || len(results) < limit {
			info, err := d.Info()
			modTime := int64(0)
			if err == nil {
				modTime = info.ModTime().UnixNano()
			}
			results = append(results, fileSearchResult{path: relSlash, modTime: modTime})
		}

		if limit > 0 && len(results) >= limit {
			return errStopWalk
		}

		return nil
	})

	if errors.Is(err, errStopWalk) {
		return results, totalIncluded, nil
	}
	if err != nil {
		return results, totalIncluded, err
	}

	return results, totalIncluded, nil
}

func sortFileResults(results []fileSearchResult, sortMode string) {
	switch sortMode {
	case "path":
		sort.Slice(results, func(i, j int) bool {
			return results[i].path < results[j].path
		})
	case "mtime":
		sort.Slice(results, func(i, j int) bool {
			return results[i].modTime > results[j].modTime
		})
	}
}

func isExcluded(path string, patterns []string) bool {
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}

		ok, err := doublestar.PathMatch(pattern, path)
		if err == nil && ok {
			return true
		}
		if err == nil {
			ok, _ = doublestar.PathMatch("**/"+pattern, path)
			if ok {
				return true
			}
		}
	}
	return false
}

func isDefaultPrunedDir(path string) bool {
	name := filepath.Base(filepath.FromSlash(path))
	_, ok := defaultPrunedDirs[name]
	return ok
}

// isHiddenPath checks if any component of the path is hidden (starts with '.')
func isHiddenPath(path string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for _, part := range parts {
		if strings.HasPrefix(part, ".") && part != "." && part != ".." {
			return true
		}
	}
	return false
}

// Ensure FindFilesTool implements Tool.
var _ Tool = (*FindFilesTool)(nil)
