//go:build !windows

package main

import (
	"context"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/heavyslot"
)

func TestRunInSlotsReturnsExitCodeAndStopsHungCommands(t *testing.T) {
	t.Setenv(heavyslot.DirEnv, t.TempDir())
	t.Setenv(heavyslot.HeldEnv, "")
	script := `test "$` + heavyslot.HeldEnv + `" = 1 && exit 7`
	if code, err := runInSlots(context.Background(), []string{"sh", "-c", script}, 1, 0, "sh"); err != nil || code != 7 {
		t.Fatalf("code = %d, err = %v, want 7", code, err)
	}
	started := time.Now()
	code, err := runInSlots(context.Background(), []string{"sh", "-c", "sleep 30 & wait"}, 1, 300*time.Millisecond, "hung")
	if err != nil || code != slotTimeoutExitCode || time.Since(started) > 10*time.Second {
		t.Fatalf("hung command: code = %d, err = %v after %s", code, err, time.Since(started))
	}
	if usage, _ := heavyslot.CurrentUsage(); usage.Used != 0 {
		t.Fatalf("slots stayed held: %+v", usage)
	}
}
