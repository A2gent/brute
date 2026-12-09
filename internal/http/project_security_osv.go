package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	osvBatchSize          = 1000
	osvDetailsConcurrency = 8
)

var (
	osvBaseURL    = "https://api.osv.dev"
	osvHTTPClient = &http.Client{Timeout: 60 * time.Second}
)

type osvPackageKey struct {
	ecosystem string
	name      string
	version   string
}

type osvVulnDetails struct {
	ID       string   `json:"id"`
	Aliases  []string `json:"aliases"`
	Summary  string   `json:"summary"`
	Details  string   `json:"details"`
	Severity []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
	Affected []struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		} `json:"package"`
		Ranges []struct {
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
	} `json:"affected"`
}

func applyOSVVulnerabilities(ctx context.Context, deps []ProjectSecurityDependency) error {
	var keys []osvPackageKey
	index := map[osvPackageKey]bool{}
	for i := range deps {
		if deps[i].Ecosystem == securityEcosystemDocker {
			continue
		}
		key := osvPackageKey{ecosystem: deps[i].Ecosystem, name: deps[i].Name, version: deps[i].Version}
		if !index[key] {
			index[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}

	idsByKey, err := queryOSVBatch(ctx, keys)
	if err != nil {
		return err
	}
	uniqueIDs := map[string]bool{}
	for _, ids := range idsByKey {
		for _, id := range ids {
			uniqueIDs[id] = true
		}
	}
	details, detailsErr := fetchOSVDetails(ctx, uniqueIDs)

	for i := range deps {
		if deps[i].Ecosystem == securityEcosystemDocker {
			continue
		}
		deps[i].Checked = true
		key := osvPackageKey{ecosystem: deps[i].Ecosystem, name: deps[i].Name, version: deps[i].Version}
		for _, id := range idsByKey[key] {
			deps[i].Vulnerabilities = append(deps[i].Vulnerabilities, buildSecurityVulnerability(id, details[id], deps[i]))
		}
	}
	return detailsErr
}

func queryOSVBatch(ctx context.Context, keys []osvPackageKey) (map[osvPackageKey][]string, error) {
	type osvQuery struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		} `json:"package"`
		Version string `json:"version"`
	}
	result := map[osvPackageKey][]string{}
	for start := 0; start < len(keys); start += osvBatchSize {
		chunk := keys[start:min(start+osvBatchSize, len(keys))]
		queries := make([]osvQuery, len(chunk))
		for i, key := range chunk {
			queries[i].Package.Name = key.name
			queries[i].Package.Ecosystem = key.ecosystem
			queries[i].Version = key.version
		}
		body, _ := json.Marshal(map[string]any{"queries": queries})
		var response struct {
			Results []struct {
				Vulns []struct {
					ID string `json:"id"`
				} `json:"vulns"`
			} `json:"results"`
		}
		if err := doOSVRequest(ctx, http.MethodPost, osvBaseURL+"/v1/querybatch", body, &response); err != nil {
			return nil, err
		}
		for i, item := range response.Results {
			if i >= len(chunk) {
				break
			}
			for _, vuln := range item.Vulns {
				result[chunk[i]] = append(result[chunk[i]], vuln.ID)
			}
		}
	}
	return result, nil
}

func fetchOSVDetails(ctx context.Context, ids map[string]bool) (map[string]*osvVulnDetails, error) {
	details := map[string]*osvVulnDetails{}
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	sem := make(chan struct{}, osvDetailsConcurrency)
	for id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			var vuln osvVulnDetails
			err := doOSVRequest(ctx, http.MethodGet, osvBaseURL+"/v1/vulns/"+id, nil, &vuln)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			details[id] = &vuln
		}(id)
	}
	wg.Wait()
	return details, firstErr
}

func doOSVRequest(ctx context.Context, method, url string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := osvHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: HTTP %d", method, url, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func buildSecurityVulnerability(id string, details *osvVulnDetails, dep ProjectSecurityDependency) ProjectSecurityVulnerability {
	vuln := ProjectSecurityVulnerability{ID: id, Aliases: []string{}, Severity: "unknown", URL: "https://osv.dev/vulnerability/" + id}
	if details == nil {
		return vuln
	}
	var cves, others []string
	for _, alias := range details.Aliases {
		if strings.HasPrefix(alias, "CVE-") {
			cves = append(cves, alias)
		} else {
			others = append(others, alias)
		}
	}
	vuln.Aliases = append(append(vuln.Aliases, cves...), others...)
	vuln.Summary = strings.TrimSpace(details.Summary)
	if vuln.Summary == "" {
		vuln.Summary = strings.TrimSpace(strings.SplitN(strings.TrimSpace(details.Details), "\n", 2)[0])
	}
	vuln.Severity = osvSeverityLabel(details)
	vuln.FixedVersion = osvFixedVersion(details, dep)
	return vuln
}

func osvSeverityLabel(details *osvVulnDetails) string {
	switch strings.ToUpper(strings.TrimSpace(details.DatabaseSpecific.Severity)) {
	case "CRITICAL":
		return "critical"
	case "HIGH":
		return "high"
	case "MODERATE", "MEDIUM":
		return "medium"
	case "LOW":
		return "low"
	}
	best := -1.0
	for _, severity := range details.Severity {
		if score, ok := parseCVSSScore(severity.Score); ok && score > best {
			best = score
		}
	}
	switch {
	case best >= 9:
		return "critical"
	case best >= 7:
		return "high"
	case best >= 4:
		return "medium"
	case best > 0:
		return "low"
	}
	return "unknown"
}

func osvFixedVersion(details *osvVulnDetails, dep ProjectSecurityDependency) string {
	best := ""
	for _, affected := range details.Affected {
		if !strings.EqualFold(affected.Package.Name, dep.Name) || !strings.EqualFold(affected.Package.Ecosystem, dep.Ecosystem) {
			continue
		}
		for _, rng := range affected.Ranges {
			for _, event := range rng.Events {
				fixed := event["fixed"]
				if fixed == "" || compareSecurityVersions(fixed, dep.Version) <= 0 {
					continue
				}
				if best == "" || compareSecurityVersions(fixed, best) < 0 {
					best = fixed
				}
			}
		}
	}
	return best
}

func compareSecurityVersions(left, right string) int {
	a, b := securityVersionParts(left), securityVersionParts(right)
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func securityVersionParts(version string) []int {
	core, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(version), "v"), "-")
	var parts []int
	for _, field := range strings.FieldsFunc(core, func(r rune) bool { return r < '0' || r > '9' }) {
		value, _ := strconv.Atoi(field)
		parts = append(parts, value)
	}
	return parts
}

var cvssV3Weights = map[string]map[string]float64{
	"AV": {"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2},
	"AC": {"L": 0.77, "H": 0.44},
	"UI": {"N": 0.85, "R": 0.62},
	"C":  {"H": 0.56, "L": 0.22, "N": 0},
	"I":  {"H": 0.56, "L": 0.22, "N": 0},
	"A":  {"H": 0.56, "L": 0.22, "N": 0},
}

func parseCVSSScore(score string) (float64, bool) {
	score = strings.TrimSpace(score)
	if value, err := strconv.ParseFloat(score, 64); err == nil {
		return value, true
	}
	if !strings.HasPrefix(score, "CVSS:3") {
		return 0, false
	}
	metrics := map[string]string{}
	for _, part := range strings.Split(score, "/")[1:] {
		if key, value, ok := strings.Cut(part, ":"); ok {
			metrics[key] = value
		}
	}
	values := map[string]float64{}
	for metric, weights := range cvssV3Weights {
		weight, ok := weights[metrics[metric]]
		if !ok {
			return 0, false
		}
		values[metric] = weight
	}
	changed := metrics["S"] == "C"
	pr, ok := map[string]float64{"N": 0.85, "L": 0.62, "H": 0.27}[metrics["PR"]]
	if !ok {
		return 0, false
	}
	if changed && metrics["PR"] == "L" {
		pr = 0.68
	} else if changed && metrics["PR"] == "H" {
		pr = 0.5
	}
	iss := 1 - (1-values["C"])*(1-values["I"])*(1-values["A"])
	impact := 6.42 * iss
	if changed {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	if impact <= 0 {
		return 0, true
	}
	exploitability := 8.22 * values["AV"] * values["AC"] * pr * values["UI"]
	base := impact + exploitability
	if changed {
		base *= 1.08
	}
	return math.Ceil(math.Min(base, 10)*10) / 10, true
}
