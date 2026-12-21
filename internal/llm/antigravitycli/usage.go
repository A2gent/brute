package antigravitycli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const usageCommandTimeout = 60 * time.Second

type QuotaSummary struct {
	Groups []QuotaGroup
}

type QuotaGroup struct {
	DisplayName string
	Buckets     []QuotaBucket
}

type QuotaBucket struct {
	Window            string
	ResetTime         string
	RemainingFraction float64
}

func FetchUsage(ctx context.Context) (QuotaSummary, error) {
	executable, err := ResolveExecutable("")
	if err != nil {
		return QuotaSummary{}, fmt.Errorf("Antigravity CLI is not available")
	}
	ctx, cancel := context.WithTimeout(ctx, usageCommandTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, executable, "usage", "--json")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return QuotaSummary{}, fmt.Errorf("agy usage failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return ParseUsageOutput(out)
}

type usageJSONPayload struct {
	Status   string `json:"status"`
	Error    string `json:"error"`
	Response string `json:"response"`
	Command  *struct {
		Data *struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					Name              string  `json:"name"`
					Window            string  `json:"window"`
					Disabled          bool    `json:"disabled"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func ParseUsageOutput(out []byte) (QuotaSummary, error) {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		if summary, ok, err := parseUsageJSON(trimmed); ok || err != nil {
			return summary, err
		}
	}
	return parseUsageTSV(out)
}

func parseUsageJSON(out []byte) (QuotaSummary, bool, error) {
	var payload usageJSONPayload
	if err := json.Unmarshal(out, &payload); err != nil {
		return QuotaSummary{}, false, nil
	}
	if payload.Status != "" && !strings.EqualFold(payload.Status, "SUCCESS") {
		return QuotaSummary{}, true, fmt.Errorf("agy usage failed: %s", firstNonEmpty(payload.Error, payload.Status))
	}
	if payload.Command != nil && payload.Command.Data != nil && len(payload.Command.Data.Groups) > 0 {
		var summary QuotaSummary
		for _, g := range payload.Command.Data.Groups {
			name := strings.TrimSpace(g.Name)
			if name == "" {
				continue
			}
			var buckets []QuotaBucket
			for _, b := range g.Buckets {
				if b.Disabled {
					continue
				}
				window := strings.TrimSpace(b.Window)
				if window == "" {
					window = usageWindow(b.Name)
				}
				buckets = append(buckets, QuotaBucket{
					Window:            window,
					ResetTime:         strings.TrimSpace(b.ResetTime),
					RemainingFraction: b.RemainingFraction,
				})
			}
			if len(buckets) > 0 {
				summary.Groups = append(summary.Groups, QuotaGroup{DisplayName: name, Buckets: buckets})
			}
		}
		if len(summary.Groups) > 0 {
			return summary, true, nil
		}
	}
	if strings.TrimSpace(payload.Response) != "" {
		summary, err := parseUsageTSV([]byte(payload.Response))
		return summary, true, err
	}
	return QuotaSummary{}, true, fmt.Errorf("agy usage returned no quota rows")
}

func parseUsageTSV(out []byte) (QuotaSummary, error) {
	var summary QuotaSummary
	groupIndex := map[string]int{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) < 3 || !strings.HasSuffix(fields[2], "%") {
			continue
		}
		name := strings.TrimSpace(fields[0])
		remaining, err := strconv.ParseFloat(strings.TrimSuffix(fields[2], "%"), 64)
		if name == "" || err != nil {
			continue
		}
		bucket := QuotaBucket{
			Window:            usageWindow(fields[1]),
			RemainingFraction: remaining / 100,
		}
		if len(fields) > 3 {
			bucket.ResetTime = strings.TrimSpace(fields[3])
		}
		i, ok := groupIndex[name]
		if !ok {
			i = len(summary.Groups)
			groupIndex[name] = i
			summary.Groups = append(summary.Groups, QuotaGroup{DisplayName: name})
		}
		summary.Groups[i].Buckets = append(summary.Groups[i].Buckets, bucket)
	}
	if len(summary.Groups) == 0 {
		return QuotaSummary{}, fmt.Errorf("agy /usage returned no quota rows")
	}
	return summary, nil
}

func usageWindow(label string) string {
	lower := strings.ToLower(label)
	switch {
	case strings.Contains(lower, "weekly"):
		return "weekly"
	case strings.Contains(lower, "five hour"), strings.Contains(lower, "5h"):
		return "5h"
	default:
		return lower
	}
}
