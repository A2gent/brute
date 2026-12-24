//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const stderrHelperEnv = "AAGENT_TEST_STDERR_LOG"

func TestRedirectStderrHelper(t *testing.T) {
	logPath := os.Getenv(stderrHelperEnv)
	if logPath == "" {
		t.Skip("helper process")
	}
	restore, err := redirectStderr(logPath)
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr.WriteString("during-tui\n")
	if os.Getenv(stderrHelperEnv+"_CRASH") != "" {
		done := make(chan struct{})
		go func() { panic("crash-in-tui") }()
		<-done
	}
	restore()
	restore()
	os.Stderr.WriteString("after-tui\n")
}

func runStderrHelper(t *testing.T, extraEnv ...string) (terminal, logged string, err error) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "aagent.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestRedirectStderrHelper$")
	cmd.Env = append(append(os.Environ(), stderrHelperEnv+"="+logPath), extraEnv...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err = cmd.Run()
	content, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return stderr.String(), string(content), err
}

func TestRedirectStderrSendsOutputToLogUntilRestored(t *testing.T) {
	terminal, logged, err := runStderrHelper(t)
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, terminal)
	}
	if strings.Contains(terminal, "during-tui") || !strings.Contains(terminal, "after-tui") {
		t.Fatalf("terminal stderr = %q, want only output after restore", terminal)
	}
	if !strings.Contains(logged, "during-tui") || strings.Contains(logged, "after-tui") {
		t.Fatalf("log = %q, want only output before restore", logged)
	}
}

func TestRedirectStderrKeepsCrashTraceOnTerminal(t *testing.T) {
	terminal, logged, err := runStderrHelper(t, stderrHelperEnv+"_CRASH=1")
	if err == nil {
		t.Fatal("helper should crash")
	}
	if !strings.Contains(terminal, "crash-in-tui") || !strings.Contains(logged, "crash-in-tui") {
		t.Fatalf("crash trace missing: terminal=%q log=%q", terminal, logged)
	}
}
