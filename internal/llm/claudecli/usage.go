package claudecli

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const usageCommandTimeout = 45 * time.Second

var usageLineRe = regexp.MustCompile(`^Current (session|week \(all models\)):\s*(\d+)% used(?:\s*·\s*resets (.+))?$`)

// UsageWindow is one rate-limit row printed by `claude -p /usage`.
type UsageWindow struct {
	Weekly      bool
	UsedPercent int
	ResetText   string
}

// FetchUsage runs `claude -p /usage` and parses the session and weekly rows.
func FetchUsage(ctx context.Context, options Options, runner CommandRunner) ([]UsageWindow, error) {
	binary, err := ResolveExecutable(options.Executable)
	if err != nil {
		return nil, fmt.Errorf("Claude CLI executable was not found")
	}
	env := options.Environment
	if env == nil {
		env = os.Environ()
	}
	if runner == nil {
		runner = execCommandRunner{}
	}
	ctx, cancel := context.WithTimeout(ctx, usageCommandTimeout)
	defer cancel()
	stdout, stderr, err := runner.Run(ctx, binary, []string{"-p", "/usage"}, env)
	if err != nil {
		return nil, fmt.Errorf("claude /usage failed: %w: %s", err, firstOutputLine(stderr))
	}
	windows := ParseUsageOutput(stdout)
	if len(windows) == 0 {
		return nil, fmt.Errorf("claude /usage returned no usage rows")
	}
	return windows, nil
}

// ParseUsageOutput reads rows shaped as "Current week (all models): 11% used · resets Dec 11 at 5am (Europe/Tallinn)".
func ParseUsageOutput(out string) []UsageWindow {
	var windows []UsageWindow
	for _, line := range strings.Split(out, "\n") {
		match := usageLineRe.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		used, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		windows = append(windows, UsageWindow{
			Weekly:      match[1] != "session",
			UsedPercent: used,
			ResetText:   strings.TrimSpace(match[3]),
		})
	}
	return windows
}
