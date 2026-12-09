package http

import (
	"bufio"
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

const (
	securityEcosystemNPM       = "npm"
	securityEcosystemGo        = "Go"
	securityEcosystemRubyGems  = "RubyGems"
	securityEcosystemPyPI      = "PyPI"
	securityEcosystemCrates    = "crates.io"
	securityEcosystemPackagist = "Packagist"
	securityEcosystemDocker    = "Docker"
)

type securityDependency struct {
	Name      string
	Version   string
	Ecosystem string
	Manifest  string
	Direct    bool
}

func newSecurityDep(name, version, ecosystem, manifest string, direct bool) securityDependency {
	return securityDependency{Name: name, Version: version, Ecosystem: ecosystem, Manifest: manifest, Direct: direct}
}

func parseNPMPackageLock(content []byte, manifest string) []securityDependency {
	var lock struct {
		Packages map[string]struct {
			Version         string            `json:"version"`
			Link            bool              `json:"link"`
			Dev             bool              `json:"dev"`
			Name            string            `json:"name"`
			Dependencies    map[string]string `json:"dependencies"`
			DevDependencies map[string]string `json:"devDependencies"`
		} `json:"packages"`
		Dependencies map[string]struct {
			Version string `json:"version"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(content, &lock); err != nil {
		return nil
	}
	var deps []securityDependency
	if len(lock.Packages) > 0 {
		direct := map[string]bool{}
		if root, ok := lock.Packages[""]; ok {
			for name := range root.Dependencies {
				direct[name] = true
			}
			for name := range root.DevDependencies {
				direct[name] = true
			}
		}
		for key, pkg := range lock.Packages {
			idx := strings.LastIndex(key, "node_modules/")
			if idx < 0 || pkg.Link || pkg.Version == "" {
				continue
			}
			name := key[idx+len("node_modules/"):]
			topLevel := idx == 0
			deps = append(deps, newSecurityDep(name, pkg.Version, securityEcosystemNPM, manifest, topLevel && direct[name]))
		}
		return deps
	}
	for name, pkg := range lock.Dependencies {
		if pkg.Version == "" {
			continue
		}
		deps = append(deps, newSecurityDep(name, pkg.Version, securityEcosystemNPM, manifest, false))
	}
	return deps
}

func parsePackageJSONDirectNames(content []byte) map[string]bool {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	names := map[string]bool{}
	if err := json.Unmarshal(content, &pkg); err != nil {
		return names
	}
	for name := range pkg.Dependencies {
		names[name] = true
	}
	for name := range pkg.DevDependencies {
		names[name] = true
	}
	return names
}

func parseYarnLock(content []byte, manifest string, direct map[string]bool) []securityDependency {
	var deps []securityDependency
	currentName := ""
	scanner := bufio.NewScanner(strings.NewReader(string(content)))
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") {
			currentName = ""
			if !strings.HasSuffix(line, ":") {
				continue
			}
			spec := strings.TrimSpace(strings.SplitN(strings.TrimSuffix(line, ":"), ",", 2)[0])
			spec = strings.Trim(spec, `"`)
			at := strings.LastIndex(spec, "@")
			if at <= 0 {
				continue
			}
			currentName = spec[:at]
			continue
		}
		trimmed := strings.TrimSpace(line)
		if currentName == "" || !strings.HasPrefix(trimmed, "version") {
			continue
		}
		version := strings.TrimSpace(strings.TrimPrefix(trimmed, "version"))
		version = strings.Trim(strings.TrimSpace(strings.TrimPrefix(version, ":")), `"`)
		if version != "" {
			deps = append(deps, newSecurityDep(currentName, version, securityEcosystemNPM, manifest, direct[currentName]))
		}
		currentName = ""
	}
	return deps
}

var securityPlainVersionPattern = regexp.MustCompile(`^\d+(\.\d+)*([-+][0-9A-Za-z.-]+)?$`)

func normalizeSecurityRangeVersion(raw string) string {
	value := strings.TrimSpace(raw)
	if fields := strings.Fields(value); len(fields) > 0 {
		value = fields[0]
	}
	value = strings.TrimLeft(value, "^~>=<v")
	if !securityPlainVersionPattern.MatchString(value) {
		return ""
	}
	return value
}

func parsePackageJSON(content []byte, manifest string) []securityDependency {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(content, &pkg); err != nil {
		return nil
	}
	var deps []securityDependency
	for _, group := range []map[string]string{pkg.Dependencies, pkg.DevDependencies} {
		for name, rng := range group {
			if version := normalizeSecurityRangeVersion(rng); version != "" {
				deps = append(deps, newSecurityDep(name, version, securityEcosystemNPM, manifest, true))
			}
		}
	}
	return deps
}

func parseGoMod(content []byte, manifest string) []securityDependency {
	var deps []securityDependency
	inBlock := false
	for _, rawLine := range strings.Split(string(content), "\n") {
		line := strings.TrimSpace(rawLine)
		indirect := strings.Contains(line, "// indirect")
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		switch {
		case inBlock && line == ")":
			inBlock = false
			continue
		case line == "require (":
			inBlock = true
			continue
		case strings.HasPrefix(line, "require "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "require "))
		case !inBlock:
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		deps = append(deps, newSecurityDep(fields[0], strings.TrimPrefix(fields[1], "v"), securityEcosystemGo, manifest, !indirect))
	}
	return deps
}

func parseGemfileLock(content []byte, manifest string) []securityDependency {
	lines := strings.Split(string(content), "\n")
	direct := map[string]bool{}
	section := ""
	for _, line := range lines {
		if line != "" && !strings.HasPrefix(line, " ") {
			section = strings.TrimSpace(line)
			continue
		}
		if section == "DEPENDENCIES" && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
			name := strings.Fields(strings.TrimSpace(line))
			if len(name) > 0 {
				direct[strings.TrimSuffix(name[0], "!")] = true
			}
		}
	}
	var deps []securityDependency
	section = ""
	inSpecs := false
	for _, line := range lines {
		if line != "" && !strings.HasPrefix(line, " ") {
			section = strings.TrimSpace(line)
			inSpecs = false
			continue
		}
		if section != "GEM" {
			continue
		}
		if strings.TrimSpace(line) == "specs:" {
			inSpecs = true
			continue
		}
		if !inSpecs || !strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "     ") {
			continue
		}
		entry := strings.TrimSpace(line)
		open := strings.Index(entry, " (")
		if open <= 0 || !strings.HasSuffix(entry, ")") {
			continue
		}
		name := entry[:open]
		version := entry[open+2 : len(entry)-1]
		deps = append(deps, newSecurityDep(name, version, securityEcosystemRubyGems, manifest, direct[name]))
	}
	return deps
}

func parseRequirementsTxt(content []byte, manifest string) []securityDependency {
	var deps []securityDependency
	for _, rawLine := range strings.Split(string(content), "\n") {
		line := rawLine
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = line[:idx]
		}
		if idx := strings.Index(line, ";"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		parts := strings.SplitN(line, "==", 2)
		if len(parts) != 2 || strings.HasPrefix(line, "-") {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if idx := strings.Index(name, "["); idx >= 0 {
			name = name[:idx]
		}
		version := strings.TrimSpace(strings.Fields(parts[1] + " ")[0])
		if name == "" || version == "" {
			continue
		}
		deps = append(deps, newSecurityDep(name, version, securityEcosystemPyPI, manifest, true))
	}
	return deps
}

type securityTOMLPackage struct {
	name    string
	version string
	source  string
}

func parseTOMLPackages(content []byte) []securityTOMLPackage {
	var packages []securityTOMLPackage
	var current *securityTOMLPackage
	flush := func() {
		if current != nil && current.name != "" && current.version != "" {
			packages = append(packages, *current)
		}
		current = nil
	}
	for _, rawLine := range strings.Split(string(content), "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "[") {
			flush()
			if line == "[[package]]" {
				current = &securityTOMLPackage{}
			}
			continue
		}
		if current == nil {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"`)
		switch strings.TrimSpace(key) {
		case "name":
			current.name = value
		case "version":
			current.version = value
		case "source":
			current.source = value
		}
	}
	flush()
	return packages
}

func parsePoetryLock(content []byte, manifest string) []securityDependency {
	var deps []securityDependency
	for _, pkg := range parseTOMLPackages(content) {
		deps = append(deps, newSecurityDep(pkg.name, pkg.version, securityEcosystemPyPI, manifest, false))
	}
	return deps
}

func parseCargoLock(content []byte, manifest string) []securityDependency {
	var deps []securityDependency
	for _, pkg := range parseTOMLPackages(content) {
		if !strings.HasPrefix(pkg.source, "registry+") {
			continue
		}
		deps = append(deps, newSecurityDep(pkg.name, pkg.version, securityEcosystemCrates, manifest, false))
	}
	return deps
}

func parseComposerLock(content []byte, manifest string) []securityDependency {
	type composerPackage struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	var lock struct {
		Packages    []composerPackage `json:"packages"`
		PackagesDev []composerPackage `json:"packages-dev"`
	}
	if err := json.Unmarshal(content, &lock); err != nil {
		return nil
	}
	var deps []securityDependency
	for _, pkg := range append(lock.Packages, lock.PackagesDev...) {
		if pkg.Name == "" || pkg.Version == "" {
			continue
		}
		deps = append(deps, newSecurityDep(pkg.Name, strings.TrimPrefix(pkg.Version, "v"), securityEcosystemPackagist, manifest, false))
	}
	return deps
}

func splitSecurityImageRef(ref string) (string, string) {
	ref = strings.Trim(strings.TrimSpace(ref), `"'`)
	if idx := strings.Index(ref, "@"); idx >= 0 {
		ref = ref[:idx]
	}
	if idx := strings.LastIndex(ref, ":"); idx > strings.LastIndex(ref, "/") {
		return ref[:idx], ref[idx+1:]
	}
	return ref, "latest"
}

func parseDockerfile(content []byte, manifest string) []securityDependency {
	var deps []securityDependency
	aliases := map[string]bool{}
	for _, rawLine := range strings.Split(string(content), "\n") {
		fields := strings.Fields(rawLine)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		args := fields[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			args = args[1:]
		}
		if len(args) == 0 {
			continue
		}
		image := args[0]
		lower := strings.ToLower(image)
		skip := lower == "scratch" || aliases[lower] || strings.Contains(image, "$")
		if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
			aliases[strings.ToLower(args[2])] = true
		}
		if skip {
			continue
		}
		name, version := splitSecurityImageRef(image)
		deps = append(deps, newSecurityDep(name, version, securityEcosystemDocker, manifest, true))
	}
	return deps
}

func parseComposeImages(content []byte, manifest string) []securityDependency {
	var deps []securityDependency
	for _, rawLine := range strings.Split(string(content), "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rawLine), "-"))
		value, ok := strings.CutPrefix(line, "image:")
		if !ok {
			continue
		}
		if idx := strings.Index(value, " #"); idx >= 0 {
			value = value[:idx]
		}
		value = strings.TrimSpace(value)
		if value == "" || strings.Contains(value, "$") {
			continue
		}
		name, version := splitSecurityImageRef(value)
		deps = append(deps, newSecurityDep(name, version, securityEcosystemDocker, manifest, true))
	}
	return deps
}

func isSecurityDockerfile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "dockerfile") || strings.HasSuffix(lower, ".dockerfile")
}

func isSecurityComposeFile(name string) bool {
	lower := strings.ToLower(name)
	ext := path.Ext(lower)
	if ext != ".yml" && ext != ".yaml" {
		return false
	}
	return strings.HasPrefix(lower, "docker-compose") || strings.HasPrefix(lower, "compose")
}

func isSecurityRequirementsFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "requirements") && strings.HasSuffix(lower, ".txt")
}
