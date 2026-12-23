//go:build !windows

package heavyslot

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func set[T any](t *testing.T, target *T, value T) {
	t.Helper()
	previous := *target
	*target = value
	t.Cleanup(func() { *target = previous })
}

func lowMemory(t *testing.T, freeMB float64) {
	t.Helper()
	useSlots(t, "4")
	t.Setenv(MemoryEnv, "8192")
	set(t, &availableMB, func() float64 { return freeMB })
}

func background(t *testing.T, cores int, label string, memory bool) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	started, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		if slots, err := acquire(ctx, cores, label, memory); err == nil {
			close(started)
			<-ctx.Done()
			slots.Release()
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	return started
}

func hasStarted(started <-chan struct{}) bool {
	select {
	case <-started:
		return true
	default:
		return false
	}
}

func startsWithin(started <-chan struct{}, limit time.Duration) bool {
	select {
	case <-started:
		return true
	case <-time.After(limit):
		return false
	}
}

func TestLowMemoryHoldsAJobOnlyWhileOthersRun(t *testing.T) {
	lowMemory(t, 100)
	first, err := AcquireWithMemory(context.Background(), 1, "alone")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second := background(t, 1, "second", true)
	if startsWithin(second, 1200*time.Millisecond) {
		t.Fatal("a job started without free memory")
	}
	first.Release()
	if !startsWithin(second, 5*time.Second) {
		t.Fatal("the job kept waiting on an idle machine")
	}
}

func TestAJobShortOfMemoryKeepsNeitherQueueNorSlots(t *testing.T) {
	for _, test := range []struct {
		name                  string
		running, hungry, next int
	}{{"cores free", 1, 3, 3}, {"cores busy", 2, 4, 1}} {
		t.Run(test.name, func(t *testing.T) {
			lowMemory(t, 100)
			set(t, &patience, 0)
			first := take(t, test.running, "first")
			defer first.Release()
			hungry := background(t, test.hungry, "hungry", true)
			if startsWithin(hungry, 1200*time.Millisecond) {
				t.Fatal("the hungry job started")
			}
			if !startsWithin(background(t, test.next, "other", false), 5*time.Second) {
				t.Fatal("the hungry job blocked another one")
			}
			if hasStarted(hungry) {
				t.Fatal("the hungry job started")
			}
		})
	}
}

func TestForcedStartsAreSpacedOut(t *testing.T) {
	lowMemory(t, 100)
	set(t, &memoryPatience, 600*time.Millisecond)
	set(t, &forcedGap, 10*time.Minute)
	stamp := filepath.Join(Dir(), "low-memory-start")
	future := time.Now().Add(time.Hour)
	if err := os.WriteFile(stamp, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stamp, future, future); err != nil {
		t.Fatal(err)
	}
	first := take(t, 1, "first")
	defer first.Release()
	second, third := background(t, 1, "second", true), background(t, 1, "third", true)
	time.Sleep(2500 * time.Millisecond)
	if a, b := hasStarted(second), hasStarted(third); a == b {
		t.Fatalf("started: second %v, third %v, want exactly one", a, b)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stamp, past, past); err != nil {
		t.Fatal(err)
	}
	if !startsWithin(second, 5*time.Second) || !startsWithin(third, 5*time.Second) {
		t.Fatal("the next forced start never came")
	}
}

func TestYoungJobsHaveMemorySetAside(t *testing.T) {
	lowMemory(t, 8192+1.5*growthMB)
	first := take(t, 1, "same")
	defer first.Release()
	if !startsWithin(background(t, 1, "same", true), 5*time.Second) {
		t.Fatal("one young job left enough memory")
	}
	third := background(t, 1, "same", true)
	if startsWithin(third, 1200*time.Millisecond) {
		t.Fatal("two young jobs with one label counted as one")
	}
	old := time.Now().Add(-time.Minute)
	for index := range 4 {
		if err := os.Chtimes(slotPath(Dir(), index), old, old); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if !startsWithin(third, 5*time.Second) {
		t.Fatal("grown jobs still had memory set aside")
	}
}

func TestMemoryFloorIsOffInsideGitHooks(t *testing.T) {
	t.Setenv(MemoryEnv, "")
	t.Setenv(hookEnv, "")
	if err := os.Unsetenv(hookEnv); err != nil {
		t.Fatal(err)
	}
	if floor := memoryFloor(); floor != memoryFloorMB {
		t.Fatalf("floor = %v", floor)
	}
	t.Setenv(hookEnv, ".git/index.lock")
	if floor := memoryFloor(); floor != 0 {
		t.Fatalf("floor in a hook = %v", floor)
	}
}

func TestFreeMemoryLeavesOutMemoryInUse(t *testing.T) {
	report := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                              65536.
Pages active:                          1000000.
Pages speculative:                       65536.
File-backed pages:                      131072.
Pages purgeable:                             0.
"Translation faults":                  9999999.
`
	if free, ok := parseVMStat(report); !ok || free != 3072 {
		t.Fatalf("vm_stat = %v, %v", free, ok)
	}
	if free, ok := parseMeminfo("MemTotal: 9 kB\nMemAvailable:   2097152 kB\n"); !ok || free != 2048 {
		t.Fatalf("meminfo = %v, %v", free, ok)
	}
	if _, ok := parseVMStat("nothing"); ok {
		t.Fatal("parsed an empty report")
	}
	if free := readAvailableMB(); free <= 0 || math.IsNaN(free) {
		t.Fatalf("this machine reports %v MB", free)
	}
}
