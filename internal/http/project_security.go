package http

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	securityScanTimeout = 2 * time.Minute
	securityMaxDepth    = 6
)

type ProjectSecurityVulnerability struct {
	ID           string   `json:"id"`
	Aliases      []string `json:"aliases"`
	Summary      string   `json:"summary"`
	Severity     string   `json:"severity"`
	FixedVersion string   `json:"fixed_version,omitempty"`
	URL          string   `json:"url"`
}

type ProjectSecurityDependency struct {
	Name            string                         `json:"name"`
	Version         string                         `json:"version"`
	Ecosystem       string                         `json:"ecosystem"`
	Manifest        string                         `json:"manifest"`
	Direct          bool                           `json:"direct"`
	Checked         bool                           `json:"checked"`
	Vulnerabilities []ProjectSecurityVulnerability `json:"vulnerabilities"`
}

type ProjectSecurityManifest struct {
	Path      string `json:"path"`
	Ecosystem string `json:"ecosystem"`
	Count     int    `json:"count"`
}

type ProjectSecuritySummary struct {
	Total      int `json:"total"`
	Vulnerable int `json:"vulnerable"`
	Critical   int `json:"critical"`
	High       int `json:"high"`
	Medium     int `json:"medium"`
	Low        int `json:"low"`
	Unknown    int `json:"unknown"`
}

type ProjectSecurityScanResult struct {
	Status       string                      `json:"status"`
	ScannedAt    string                      `json:"scanned_at,omitempty"`
	Folder       string                      `json:"folder,omitempty"`
	Manifests    []ProjectSecurityManifest   `json:"manifests"`
	Dependencies []ProjectSecurityDependency `json:"dependencies"`
	Summary      ProjectSecuritySummary      `json:"summary"`
	Error        string                      `json:"error,omitempty"`
}

var (
	projectSecurityCacheMu sync.Mutex
	projectSecurityCache   = map[string]ProjectSecurityScanResult{}
)

var securitySkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "dist": true, "build": true, ".venv": true,
	"venv": true, "target": true, ".next": true, "coverage": true, "tmp": true,
}

func (s *Server) handleProjectSecurityGet(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}
	projectSecurityCacheMu.Lock()
	result, ok := projectSecurityCache[projectID]
	projectSecurityCacheMu.Unlock()
	if !ok {
		s.jsonResponse(w, http.StatusOK, ProjectSecurityScanResult{Status: "idle", Manifests: []ProjectSecurityManifest{}, Dependencies: []ProjectSecurityDependency{}})
		return
	}
	s.jsonResponse(w, http.StatusOK, result)
}

func (s *Server) handleProjectSecurityScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID string `json:"projectID"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	projectID := strings.TrimSpace(req.ProjectID)
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}
	folder, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), securityScanTimeout)
	defer cancel()
	result := scanProjectSecurity(ctx, folder)
	projectSecurityCacheMu.Lock()
	projectSecurityCache[projectID] = result
	projectSecurityCacheMu.Unlock()
	s.jsonResponse(w, http.StatusOK, result)
}

func scanProjectSecurity(ctx context.Context, folder string) ProjectSecurityScanResult {
	result := ProjectSecurityScanResult{
		Status:       "done",
		ScannedAt:    time.Now().UTC().Format(time.RFC3339),
		Folder:       folder,
		Manifests:    []ProjectSecurityManifest{},
		Dependencies: []ProjectSecurityDependency{},
	}
	deps, manifests, err := collectSecurityDependencies(folder)
	result.Manifests = manifests
	if err != nil {
		result.Error = err.Error()
	}
	for _, dep := range deps {
		result.Dependencies = append(result.Dependencies, ProjectSecurityDependency{
			Name: dep.Name, Version: dep.Version, Ecosystem: dep.Ecosystem, Manifest: dep.Manifest, Direct: dep.Direct,
			Vulnerabilities: []ProjectSecurityVulnerability{},
		})
	}
	if osvErr := applyOSVVulnerabilities(ctx, result.Dependencies); osvErr != nil {
		result.Error = "OSV query failed: " + osvErr.Error()
	}
	sortSecurityDependencies(result.Dependencies)
	result.Summary = summarizeSecurityDependencies(result.Dependencies)
	return result
}

func collectSecurityDependencies(root string) ([]securityDependency, []ProjectSecurityManifest, error) {
	filesByDir := map[string][]string{}
	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() && current != root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, current)
		if entry.IsDir() {
			if current == root {
				return nil
			}
			if securitySkipDirs[entry.Name()] || strings.HasPrefix(entry.Name(), ".") || strings.Count(filepath.ToSlash(rel), "/") >= securityMaxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() {
			dir := filepath.Dir(rel)
			filesByDir[dir] = append(filesByDir[dir], entry.Name())
		}
		return nil
	})

	dirs := make([]string, 0, len(filesByDir))
	for dir := range filesByDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	var all []securityDependency
	manifests := []ProjectSecurityManifest{}
	seen := map[string]bool{}
	for _, dir := range dirs {
		for _, item := range securityManifestsInDir(root, dir, filesByDir[dir]) {
			count := 0
			for _, dep := range item.deps {
				key := dep.Ecosystem + "\x00" + dep.Name + "\x00" + dep.Version + "\x00" + dep.Manifest
				if seen[key] {
					continue
				}
				seen[key] = true
				all = append(all, dep)
				count++
			}
			if count > 0 {
				manifests = append(manifests, ProjectSecurityManifest{Path: item.path, Ecosystem: item.ecosystem, Count: count})
			}
		}
	}
	return all, manifests, err
}

type securityParsedManifest struct {
	path      string
	ecosystem string
	deps      []securityDependency
}

func securityManifestsInDir(root, dir string, names []string) []securityParsedManifest {
	present := map[string]bool{}
	for _, name := range names {
		present[name] = true
	}
	read := func(name string) []byte {
		content, err := os.ReadFile(filepath.Join(root, dir, name))
		if err != nil {
			return nil
		}
		return content
	}
	relPath := func(name string) string {
		return filepath.ToSlash(filepath.Join(dir, name))
	}
	var out []securityParsedManifest
	add := func(name, ecosystem string, parse func([]byte, string) []securityDependency) {
		content := read(name)
		if content == nil {
			return
		}
		out = append(out, securityParsedManifest{path: relPath(name), ecosystem: ecosystem, deps: parse(content, relPath(name))})
	}

	switch {
	case present["package-lock.json"]:
		add("package-lock.json", securityEcosystemNPM, parseNPMPackageLock)
	case present["yarn.lock"]:
		direct := map[string]bool{}
		if present["package.json"] {
			direct = parsePackageJSONDirectNames(read("package.json"))
		}
		add("yarn.lock", securityEcosystemNPM, func(content []byte, manifest string) []securityDependency {
			return parseYarnLock(content, manifest, direct)
		})
	case present["package.json"]:
		add("package.json", securityEcosystemNPM, parsePackageJSON)
	}
	if present["go.mod"] {
		add("go.mod", securityEcosystemGo, parseGoMod)
	}
	if present["Gemfile.lock"] {
		add("Gemfile.lock", securityEcosystemRubyGems, parseGemfileLock)
	}
	if present["poetry.lock"] {
		add("poetry.lock", securityEcosystemPyPI, parsePoetryLock)
	}
	if present["Cargo.lock"] {
		add("Cargo.lock", securityEcosystemCrates, parseCargoLock)
	}
	if present["composer.lock"] {
		add("composer.lock", securityEcosystemPackagist, parseComposerLock)
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	for _, name := range sorted {
		switch {
		case isSecurityRequirementsFile(name):
			add(name, securityEcosystemPyPI, parseRequirementsTxt)
		case isSecurityDockerfile(name):
			add(name, securityEcosystemDocker, parseDockerfile)
		case isSecurityComposeFile(name):
			add(name, securityEcosystemDocker, parseComposeImages)
		}
	}
	return out
}

var securitySeverityRank = map[string]int{"critical": 5, "high": 4, "medium": 3, "low": 2, "unknown": 1}

func maxSecuritySeverity(vulns []ProjectSecurityVulnerability) int {
	best := 0
	for _, vuln := range vulns {
		if rank := securitySeverityRank[vuln.Severity]; rank > best {
			best = rank
		}
	}
	return best
}

func sortSecurityDependencies(deps []ProjectSecurityDependency) {
	sort.SliceStable(deps, func(i, j int) bool {
		left, right := maxSecuritySeverity(deps[i].Vulnerabilities), maxSecuritySeverity(deps[j].Vulnerabilities)
		if left != right {
			return left > right
		}
		if deps[i].Name != deps[j].Name {
			return strings.ToLower(deps[i].Name) < strings.ToLower(deps[j].Name)
		}
		return deps[i].Manifest < deps[j].Manifest
	})
}

func summarizeSecurityDependencies(deps []ProjectSecurityDependency) ProjectSecuritySummary {
	summary := ProjectSecuritySummary{Total: len(deps)}
	for _, dep := range deps {
		if len(dep.Vulnerabilities) > 0 {
			summary.Vulnerable++
		}
		for _, vuln := range dep.Vulnerabilities {
			switch vuln.Severity {
			case "critical":
				summary.Critical++
			case "high":
				summary.High++
			case "medium":
				summary.Medium++
			case "low":
				summary.Low++
			default:
				summary.Unknown++
			}
		}
	}
	return summary
}
