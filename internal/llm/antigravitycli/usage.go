package antigravitycli

import (
	"bytes"
	"context"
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

// FetchUsage runs `agy -p /usage` and parses its quota rows.
// WHY: the CLI is the supported way to read Antigravity quota; it handles auth itself, so no keychain or private API is needed.
func FetchUsage(ctx context.Context) (QuotaSummary, error) {
	executable, err := ResolveExecutable("")
	if err != nil {
		return QuotaSummary{}, fmt.Errorf("Antigravity CLI is not available")
	}
	ctx, cancel := context.WithTimeout(ctx, usageCommandTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, executable, "-p", "/usage")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return QuotaSummary{}, fmt.Errorf("agy /usage failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return ParseUsageOutput(out)
}

// ParseUsageOutput reads rows shaped as "<group>\t<window>\t<remaining %>\t<reset RFC3339>".
func ParseUsageOutput(out []byte) (QuotaSummary, error) {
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
