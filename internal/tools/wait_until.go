package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/promptcache"
)

const (
	defaultWaitUntilInterval = 5 * time.Second
	defaultWaitUntilTimeout  = 300 * time.Second
	maxWaitUntilTimeout      = 1800 * time.Second
	maxWaitUntilCheckTimeout = 60 * time.Second
	maxWaitUntilOutputTail   = 2048
	minWaitUntilBlock        = time.Second
	waitUntilDeadlineMargin  = 2 * time.Second
	waitUntilPendingStatus   = "pending"
	waitUntilNotMetStatus    = "not_met"
	waitUntilStalledStatus   = "stalled"
)

// WaitUntilTool polls a shell condition in-process so waiting costs one LLM step
// instead of one step (and one full context re-read) per check.
type WaitUntilTool struct {
	workDir string
}

type WaitUntilParams struct {
	Command         string   `json:"command,omitempty"`
	AnyCommands     []string `json:"any_commands,omitempty"`
	FailCommand     string   `json:"fail_command,omitempty"`
	AliveCommand    string   `json:"alive_command,omitempty"`
	StatusCommand   string   `json:"status_command,omitempty"`
	LogFile         string   `json:"log_file,omitempty"`
	StallSeconds    int      `json:"stall_seconds,omitempty"`
	IntervalSeconds int      `json:"interval_seconds,omitempty"`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty"`
	Cwd             string   `json:"cwd,omitempty"`
}

func (p WaitUntilParams) conditions() []string {
	var commands []string
	for _, command := range append([]string{p.Command}, p.AnyCommands...) {
		if strings.TrimSpace(command) != "" {
			commands = append(commands, command)
		}
	}
	return commands
}

type waitCheck struct {
	command   string
	output    string
	hasStdout bool
	exitCode  int
}

func NewWaitUntilTool(workDir string) *WaitUntilTool {
	return &WaitUntilTool{workDir: workDir}
}

func (t *WaitUntilTool) Name() string {
	return "wait_until"
}

func (t *WaitUntilTool) PromptHint() string {
	return "Do not poll state manually with repeated checks or sleep loops; use wait_until. Set timeout_seconds to the real expected duration of the job (up to 1800) and pass alive_command and fail_command; do not shorten it for prompt cache or tool call limits, the tool returns Status: pending in safe slices by itself."
}

func (t *WaitUntilTool) Description() string {
	return `Poll a shell check until it exits 0, without extra LLM steps (file appears, server up, job done); for delegated agents use wait_for_agent.
Set timeout_seconds to the real expected duration, never a short slice.
For background jobs always pass alive_command (and fail_command) to notice a crash, and log_file to see progress.
Fails when fail_command matches or the job exited. "pending" (time is left), "not_met" (timeout passed) and "stalled" (no progress) are not errors: call again to keep waiting.`
}

func (t *WaitUntilTool) Manual() string {
	return `- command and any_commands may be combined; the first check to exit 0 ends the wait and is reported as "Matched".
- When the wait ends "pending" or "not_met" and the checks printed nothing to stdout, the result includes the status_command output (5s limit) and the size, age and last 10 lines of log_file. "stalled" always includes them.
- stall_seconds needs log_file or status_command. With both, a change in either counts as progress. With log_file alone the file age counts, so a stall is noticed across repeated calls; status_command output is compared only within one call and must not contain a clock.
- Useful status_command: "brute slot status" shows the heavy slot queue.
- Relative log_file paths resolve from cwd.`
}

func (t *WaitUntilTool) Schema() map[string]interface{} {
	property := func(kind, description string) map[string]interface{} {
		return map[string]interface{}{"type": kind, "description": description}
	}
	anyCommands := property("array", "Checks for parallel jobs: ends when any exits 0")
	anyCommands["items"] = map[string]interface{}{"type": "string"}
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"command":          property("string", "Shell check, e.g. `test -f out`; required unless any_commands is set"),
			"any_commands":     anyCommands,
			"fail_command":     property("string", "Fail early when it exits 0, e.g. `grep -q ERROR job.log`"),
			"alive_command":    property("string", "Fail early when it exits non-zero, e.g. `kill -0 1234`"),
			"log_file":         property("string", "Job log; tail shown if unmet"),
			"status_command":   property("string", "Progress command; output shown if unmet"),
			"stall_seconds":    property("integer", "End early if log_file/status_command is unchanged this long"),
			"interval_seconds": property("integer", "Seconds between checks (default 5)"),
			"timeout_seconds":  property("integer", "Expected job duration (default 300, max 1800)"),
			"cwd":              property("string", "Working directory"),
		},
	}
}

func (t *WaitUntilTool) Execute(ctx context.Context, params json.RawMessage) (*Result, error) {
	var p WaitUntilParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}
	conditions := p.conditions()
	if len(conditions) == 0 {
		return &Result{Success: false, Error: "command or any_commands is required"}, nil
	}
	if _, err := BashPath(); err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}
	interval := defaultWaitUntilInterval
	if p.IntervalSeconds > 0 {
		interval = time.Duration(p.IntervalSeconds) * time.Second
	}
	timeout := defaultWaitUntilTimeout
	if p.TimeoutSeconds > 0 {
		timeout = min(time.Duration(p.TimeoutSeconds)*time.Second, maxWaitUntilTimeout)
	}
	workDir := t.workDir
	if p.Cwd != "" {
		workDir = p.Cwd
	}
	progress := &waitProgress{workDir: workDir, logFile: strings.TrimSpace(p.LogFile), statusCommand: strings.TrimSpace(p.StatusCommand)}
	if p.StallSeconds > 0 && !progress.enabled() {
		return &Result{Success: false, Error: "stall_seconds requires log_file or status_command"}, nil
	}
	stallAfter := time.Duration(p.StallSeconds) * time.Second

	// WHY: a long silent wait lets the provider prompt cache expire; returning
	// "pending" after one cache-safe slice makes the model's next call refresh it.
	block, clamped := promptcache.ClampWait(ctx, timeout)
	if deadline, ok := CallDeadline(ctx); ok {
		margin := waitUntilDeadlineMargin
		if progress.statusCommand != "" {
			margin += waitUntilReportTimeout
		}
		if limit := max(time.Until(deadline)-margin, minWaitUntilBlock); limit < block {
			block, clamped = limit, true
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, block)
	defer cancel()
	start := time.Now()
	attempts := 0
	var last waitCheck
	met := func(check waitCheck, metadata map[string]interface{}) *Result {
		promptcache.WaitDone(ctx)
		summary := waitUntilSummary("condition met", attempts, start, check.output)
		if len(p.AnyCommands) > 0 {
			metadata["matched_command"] = check.command
			summary += "\nMatched: " + check.command
		}
		return &Result{Success: true, Output: summary, Metadata: metadata}
	}
	for {
		attempts++
		check := runWaitChecks(waitCtx, workDir, conditions)
		if waitCtx.Err() == nil || strings.TrimSpace(check.output) != "" {
			last = check
		}
		metadata := map[string]interface{}{"attempts": attempts, "elapsed_ms": time.Since(start).Milliseconds(), "exit_code": check.exitCode}
		if check.exitCode == 0 {
			return met(check, metadata), nil
		}
		if p.FailCommand != "" {
			if fail := runWaitCheck(waitCtx, workDir, p.FailCommand); fail.exitCode == 0 {
				promptcache.WaitDone(ctx)
				return &Result{Success: false, Error: "fail_command matched", Output: waitUntilSummary("failed", attempts, start, last.output+"\n"+fail.output), Metadata: metadata}, nil
			}
		}
		if p.AliveCommand != "" {
			if alive := runWaitCheck(waitCtx, workDir, p.AliveCommand); alive.exitCode != 0 && waitCtx.Err() == nil {
				// The job may finish between the condition check and the alive check, so look once more.
				if check = runWaitChecks(waitCtx, workDir, conditions); check.exitCode == 0 {
					return met(check, metadata), nil
				}
				promptcache.WaitDone(ctx)
				return &Result{Success: false, Error: "awaited job exited before the condition was met", Output: waitUntilSummary("exited", attempts, start, check.output), Metadata: metadata}, nil
			}
		}
		if stallAfter > 0 {
			report, unchanged := progress.observe(waitCtx)
			if unchanged >= stallAfter && waitCtx.Err() == nil {
				promptcache.WaitDone(ctx)
				metadata["elapsed_ms"] = time.Since(start).Milliseconds()
				metadata["status"] = waitUntilStalledStatus
				summary := joinNonEmpty(waitUntilSummary("no progress", attempts, start, last.output), report)
				summary += fmt.Sprintf("\nStatus: %s. The condition is not met and nothing changed for %s (stall_seconds=%d). Check the awaited job; to keep waiting, call wait_until again with a larger stall_seconds.", waitUntilStalledStatus, unchanged.Round(time.Second), p.StallSeconds)
				return &Result{Success: true, Output: summary, Metadata: metadata}, nil
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return &Result{Success: false, Error: "wait canceled", Output: waitUntilSummary("canceled", attempts, start, last.output), Metadata: metadata}, nil
			}
			metadata["elapsed_ms"] = time.Since(start).Milliseconds()
			report := ""
			if !last.hasStdout {
				report = progress.finalReport(ctx)
			}
			if remaining := timeout - time.Since(start); clamped && remaining > 0 {
				seconds := max(int(remaining.Round(time.Second).Seconds()), 1)
				metadata["status"] = waitUntilPendingStatus
				metadata["remaining_seconds"] = seconds
				summary := joinNonEmpty(waitUntilSummary("still waiting", attempts, start, last.output), report)
				summary += fmt.Sprintf("\nStatus: %s. The condition is not met yet and this is not a failure: the wait returned early to keep the prompt cache warm or stay within the tool call limit. Call wait_until again with the same arguments and timeout_seconds=%d.", waitUntilPendingStatus, seconds)
				return &Result{Success: true, Output: summary, Metadata: metadata}, nil
			}
			promptcache.WaitDone(ctx)
			metadata["status"] = waitUntilNotMetStatus
			summary := joinNonEmpty(waitUntilSummary("condition not met yet", attempts, start, last.output), report)
			summary += fmt.Sprintf("\nStatus: %s. The condition is still not met after timeout_seconds=%d; this is not a failure. Check that the awaited job is not stuck, then call wait_until again with its real remaining duration (up to %d) as timeout_seconds.", waitUntilNotMetStatus, int(timeout.Seconds()), int(maxWaitUntilTimeout.Seconds()))
			return &Result{Success: true, Output: summary, Metadata: metadata}, nil
		case <-timer.C:
		}
	}
}

func runWaitChecks(ctx context.Context, workDir string, commands []string) waitCheck {
	if len(commands) == 1 {
		return runWaitCheck(ctx, workDir, commands[0])
	}
	checksCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	checks := make([]waitCheck, len(commands))
	finished := make(chan int, len(commands))
	for i, command := range commands {
		go func() {
			checks[i] = runWaitCheck(checksCtx, workDir, command)
			finished <- i
		}()
	}
	matched := -1
	for range commands {
		if i := <-finished; matched < 0 && checks[i].exitCode == 0 {
			matched = i
			cancel()
		}
	}
	if matched >= 0 {
		return checks[matched]
	}
	combined := waitCheck{exitCode: checks[0].exitCode}
	for _, check := range checks {
		combined.hasStdout = combined.hasStdout || check.hasStdout
		if output := strings.TrimSpace(check.output); output != "" {
			combined.output = joinNonEmpty(combined.output, "$ "+check.command+"\n"+output)
		}
	}
	return combined
}

func runWaitCheck(ctx context.Context, workDir, command string) waitCheck {
	checkCtx, cancel := context.WithTimeout(ctx, maxWaitUntilCheckTimeout)
	defer cancel()
	bash, err := BashPath()
	if err != nil {
		return waitCheck{command: command, output: err.Error(), exitCode: -1}
	}
	cmd := exec.CommandContext(checkCtx, bash, "-c", command)
	cmd.Dir = workDir
	cmd.Env = os.Environ()
	configureBashProcess(cmd)
	cmd.WaitDelay = bashOutputWaitDelay
	cmd.Cancel = func() error { return killBashProcess(cmd) }
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = killBashProcess(cmd)
	}
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	return waitCheck{
		command:   command,
		output:    joinNonEmpty(stdout.String(), stderr.String()),
		hasStdout: strings.TrimSpace(stdout.String()) != "",
		exitCode:  exitCode,
	}
}

func waitUntilSummary(status string, attempts int, start time.Time, output string) string {
	summary := fmt.Sprintf("%s after %d attempt(s) in %s", status, attempts, time.Since(start).Round(time.Second))
	if output = waitUntilTail(output); output != "" {
		summary += "\nLast output:\n" + output
	}
	return summary
}

var _ Tool = (*WaitUntilTool)(nil)
