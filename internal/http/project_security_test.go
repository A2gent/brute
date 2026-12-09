package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func securityDepKeys(deps []securityDependency) []string {
	keys := make([]string, 0, len(deps))
	for _, dep := range deps {
		suffix := ""
		if dep.Direct {
			suffix = "*"
		}
		keys = append(keys, dep.Name+"@"+dep.Version+suffix)
	}
	sort.Strings(keys)
	return keys
}

func assertSecurityKeys(t *testing.T, got []securityDependency, want ...string) {
	t.Helper()
	keys := securityDepKeys(got)
	sort.Strings(want)
	if len(keys) != len(want) {
		t.Fatalf("got %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("got %v, want %v", keys, want)
		}
	}
}

func TestSecurityParseNPMPackageLock(t *testing.T) {
	v3 := `{"lockfileVersion":3,"packages":{"":{"dependencies":{"lodash":"^4.17.0"}},
"node_modules/lodash":{"version":"4.17.20"},
"node_modules/a/node_modules/lodash":{"version":"3.0.0"},
"node_modules/@scope/pkg":{"version":"1.0.0"},
"node_modules/local":{"link":true}}}`
	assertSecurityKeys(t, parseNPMPackageLock([]byte(v3), "package-lock.json"), "lodash@4.17.20*", "lodash@3.0.0", "@scope/pkg@1.0.0")

	v1 := `{"lockfileVersion":1,"dependencies":{"minimist":{"version":"0.0.8"}}}`
	assertSecurityKeys(t, parseNPMPackageLock([]byte(v1), "package-lock.json"), "minimist@0.0.8")
}

func TestSecurityParseYarnAndPackageJSON(t *testing.T) {
	yarn := `# yarn lockfile v1

"@babel/core@^7.0.0", "@babel/core@^7.1.0":
  version "7.2.0"
  resolved "https://example"

lodash@^4.17.0:
  version "4.17.21"
`
	assertSecurityKeys(t, parseYarnLock([]byte(yarn), "yarn.lock", map[string]bool{"lodash": true}), "@babel/core@7.2.0", "lodash@4.17.21*")

	pkg := `{"dependencies":{"react":"^18.2.0","x":"latest","y":"git+https://a"},"devDependencies":{"vite":"~5.0.1","z":">=1.2.3 <2"}}`
	assertSecurityKeys(t, parsePackageJSON([]byte(pkg), "package.json"), "react@18.2.0*", "vite@5.0.1*", "z@1.2.3*")
}

func TestSecurityParseGoMod(t *testing.T) {
	gomod := `module example.com/x

go 1.22

require github.com/a/b v1.2.3

require (
	github.com/c/d v0.1.0 // indirect
	golang.org/x/net v0.20.0
)
`
	assertSecurityKeys(t, parseGoMod([]byte(gomod), "go.mod"), "github.com/a/b@1.2.3*", "github.com/c/d@0.1.0", "golang.org/x/net@0.20.0*")
}

func TestSecurityParseGemfileLock(t *testing.T) {
	lock := `GEM
  remote: https://rubygems.org/
  specs:
    rack (2.2.3)
    rails (7.0.1)
      rack (>= 2.0)

PLATFORMS
  ruby

DEPENDENCIES
  rails (~> 7.0)
`
	assertSecurityKeys(t, parseGemfileLock([]byte(lock), "Gemfile.lock"), "rack@2.2.3", "rails@7.0.1*")
}

func TestSecurityParsePythonRustPHP(t *testing.T) {
	req := "Django==3.2.0 # web\nrequests[socks]==2.25.0 ; python_version > '3'\nflask>=2\n-r other.txt\n"
	assertSecurityKeys(t, parseRequirementsTxt([]byte(req), "requirements.txt"), "Django@3.2.0*", "requests@2.25.0*")

	poetry := "[[package]]\nname = \"jinja2\"\nversion = \"2.11.0\"\n\n[package.dependencies]\nx = \"1\"\n\n[[package]]\nname = \"pyyaml\"\nversion = \"5.3\"\n"
	assertSecurityKeys(t, parsePoetryLock([]byte(poetry), "poetry.lock"), "jinja2@2.11.0", "pyyaml@5.3")

	cargo := "[[package]]\nname = \"app\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"time\"\nversion = \"0.1.43\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n"
	assertSecurityKeys(t, parseCargoLock([]byte(cargo), "Cargo.lock"), "time@0.1.43")

	composer := `{"packages":[{"name":"guzzlehttp/guzzle","version":"v7.0.0"}],"packages-dev":[{"name":"phpunit/phpunit","version":"9.5.0"}]}`
	assertSecurityKeys(t, parseComposerLock([]byte(composer), "composer.lock"), "guzzlehttp/guzzle@7.0.0", "phpunit/phpunit@9.5.0")
}

func TestSecurityParseDockerfileSkipsStageAliases(t *testing.T) {
	dockerfile := `FROM --platform=linux/amd64 golang:1.22 AS builder
FROM builder AS test
FROM scratch
FROM registry.example.com:5000/team/app:2.1@sha256:abc
FROM alpine
FROM ${BASE}
`
	assertSecurityKeys(t, parseDockerfile([]byte(dockerfile), "Dockerfile"),
		"golang@1.22*", "registry.example.com:5000/team/app@2.1*", "alpine@latest*")

	compose := "services:\n  db:\n    image: \"postgres:16\"\n  app:\n    image: ${APP_IMAGE}\n    build: .\n"
	assertSecurityKeys(t, parseComposeImages([]byte(compose), "docker-compose.yml"), "postgres@16*")
}

func TestSecurityCVSSScore(t *testing.T) {
	score, ok := parseCVSSScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H")
	if !ok || score != 9.8 {
		t.Fatalf("score = %v %v, want 9.8", score, ok)
	}
	score, ok = parseCVSSScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N")
	if !ok || score != 6.1 {
		t.Fatalf("score = %v %v, want 6.1", score, ok)
	}
}

func TestSecurityFixedVersionPicksNearestAboveCurrent(t *testing.T) {
	var details osvVulnDetails
	raw := `{"affected":[{"package":{"name":"ws","ecosystem":"npm"},"ranges":[
		{"events":[{"introduced":"2.1.0"},{"fixed":"5.2.8"}]},
		{"events":[{"introduced":"8.0.0"},{"fixed":"8.21.1"}]},
		{"events":[{"introduced":"8.0.0"},{"fixed":"8.30.0"}]}]}]}`
	if err := json.Unmarshal([]byte(raw), &details); err != nil {
		t.Fatal(err)
	}
	got := osvFixedVersion(&details, ProjectSecurityDependency{Name: "ws", Ecosystem: "npm", Version: "8.21.0"})
	if got != "8.21.1" {
		t.Fatalf("fixed = %q, want 8.21.1", got)
	}
}

func TestSecurityScanEndToEnd(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("web/package-lock.json", `{"lockfileVersion":3,"packages":{"":{"dependencies":{"lodash":"4"}},"node_modules/lodash":{"version":"4.17.20"},"node_modules/safe":{"version":"1.0.0"}}}`)
	write("web/package.json", `{"dependencies":{"ignored":"1.0.0"}}`)
	write("web/node_modules/x/package.json", `{"dependencies":{"nested":"1.0.0"}}`)
	write("go.mod", "module x\n\nrequire github.com/a/b v1.0.0\n")
	write("Dockerfile", "FROM node:20 AS build\nFROM build\n")

	var batchQueries int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/querybatch":
			var req struct {
				Queries []struct {
					Package struct{ Name, Ecosystem string } `json:"package"`
					Version string                           `json:"version"`
				} `json:"queries"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			batchQueries = len(req.Queries)
			results := make([]map[string]any, len(req.Queries))
			for i, q := range req.Queries {
				results[i] = map[string]any{}
				if q.Package.Name == "lodash" {
					results[i]["vulns"] = []map[string]string{{"id": "GHSA-1"}, {"id": "GHSA-2"}}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		case "/v1/vulns/GHSA-1":
			_, _ = w.Write([]byte(`{"id":"GHSA-1","aliases":["GHSA-x","CVE-2021-1"],"summary":"Prototype pollution","database_specific":{"severity":"MODERATE"},
"affected":[{"package":{"name":"lodash","ecosystem":"npm"},"ranges":[{"events":[{"introduced":"0"},{"fixed":"4.17.21"}]}]}]}`))
		case "/v1/vulns/GHSA-2":
			_, _ = w.Write([]byte(`{"id":"GHSA-2","details":"Command injection\nmore","severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	previous := osvBaseURL
	osvBaseURL = server.URL
	defer func() { osvBaseURL = previous }()

	result := scanProjectSecurity(context.Background(), root)
	if result.Error != "" {
		t.Fatalf("unexpected error: %s", result.Error)
	}
	if batchQueries != 3 {
		t.Fatalf("batch queries = %d, want 3", batchQueries)
	}
	if len(result.Manifests) != 3 || result.Summary.Total != 4 || result.Summary.Vulnerable != 1 || result.Summary.Critical != 1 || result.Summary.Medium != 1 {
		t.Fatalf("unexpected manifests/summary: %+v %+v", result.Manifests, result.Summary)
	}
	top := result.Dependencies[0]
	if top.Name != "lodash" || !top.Direct || !top.Checked || len(top.Vulnerabilities) != 2 {
		t.Fatalf("unexpected top dependency: %+v", top)
	}
	byID := map[string]ProjectSecurityVulnerability{}
	for _, vuln := range top.Vulnerabilities {
		byID[vuln.ID] = vuln
	}
	if v := byID["GHSA-1"]; v.Aliases[0] != "CVE-2021-1" || v.FixedVersion != "4.17.21" || v.Severity != "medium" || v.URL != "https://osv.dev/vulnerability/GHSA-1" {
		t.Fatalf("unexpected GHSA-1: %+v", v)
	}
	if v := byID["GHSA-2"]; v.Summary != "Command injection" || v.Severity != "critical" {
		t.Fatalf("unexpected GHSA-2: %+v", v)
	}
	for _, dep := range result.Dependencies {
		if dep.Ecosystem == securityEcosystemDocker && (dep.Checked || dep.Name != "node") {
			t.Fatalf("unexpected docker dependency: %+v", dep)
		}
	}

	osvBaseURL = "http://127.0.0.1:1"
	failed := scanProjectSecurity(context.Background(), root)
	if failed.Error == "" || len(failed.Dependencies) != 4 {
		t.Fatalf("expected error with dependency list, got %+v", failed)
	}
}
