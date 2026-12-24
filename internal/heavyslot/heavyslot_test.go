//go:build !windows

package heavyslot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func useSlots(t *testing.T, total string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(DirEnv, dir)
	t.Setenv(HeldEnv, "")
	if err := os.WriteFile(filepath.Join(dir, "capacity"), []byte(total+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func take(t *testing.T, cores int, label string) *Slots {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	slots, err := Acquire(ctx, cores, label)
	if err != nil {
		t.Fatalf("acquire %s: %v", label, err)
	}
	return slots
}

func TestAcquireWaitsForFreeCoresAndReportsHolders(t *testing.T) {
	useSlots(t, "4")
	first := take(t, 3, "blender")
	usage, ok := CurrentUsage()
	if !ok || usage.Total != 4 || usage.Used != 3 || len(usage.Holders) != 1 || usage.Holders[0].Cores != 3 {
		t.Fatalf("usage = %+v, %v", usage, ok)
	}

	short, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if _, err := Acquire(short, 2, "godot"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second acquire = %v, want deadline", err)
	}
	if usage, _ := CurrentUsage(); usage.Used != 3 {
		t.Fatalf("a cancelled waiter kept slots: %+v", usage)
	}

	first.Release()
	first.Release()
	second := take(t, 2, "godot")
	defer second.Release()
	if second.Count() != 2 {
		t.Fatalf("second holds %d", second.Count())
	}
}

func TestSmallJobPassesBigOneOnlyWhilePatienceLasts(t *testing.T) {
	previous := patience
	t.Cleanup(func() { patience = previous })
	for _, test := range []struct {
		patience time.Duration
		passes   bool
	}{{time.Minute, true}, {0, false}} {
		useSlots(t, "4")
		patience = test.patience
		running := take(t, 2, "running")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if big, err := Acquire(ctx, 4, "big"); err == nil {
				big.Release()
			}
		}()
		time.Sleep(200 * time.Millisecond)
		short, stop := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		small, err := Acquire(short, 1, "small")
		if passed := err == nil; passed != test.passes {
			t.Errorf("patience %v: small job passed = %v, want %v", test.patience, passed, test.passes)
		}
		small.Release()
		stop()
		cancel()
		<-done
		running.Release()
	}
}

func TestWaiterMakesWayForAHookJob(t *testing.T) {
	previous := patience
	t.Cleanup(func() { patience = previous })
	patience = 0
	useSlots(t, "4")
	running := take(t, 2, "running")
	defer running.Release()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *Slots, 1)
	go func() {
		big, _ := Acquire(ctx, 4, "big")
		done <- big
	}()
	defer func() {
		cancel()
		(<-done).Release()
	}()
	used := func(want int) {
		t.Helper()
		usage := Usage{}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if usage, _ = CurrentUsage(); usage.Used == want {
				return
			}
		}
		t.Fatalf("usage = %+v, want %d used", usage, want)
	}
	used(4)

	lane, err := tryLock(filepath.Join(Dir(), "hook.lock"))
	if err != nil || lane == nil {
		t.Fatalf("hook.lock = %v, %v", lane, err)
	}
	defer lane.Close()
	sign(lane, "waiting: scan")
	used(2)
	sign(lane, "scan")
	used(4)
}

func TestWaitersStartInTheOrderTheyCame(t *testing.T) {
	useSlots(t, "4")
	running := take(t, 1, "running")
	order := make(chan int, 4)
	for number := range 4 {
		go func() {
			slots, err := Acquire(context.Background(), 4, "job")
			if err != nil {
				number = -1
			}
			order <- number
			slots.Release()
		}()
		time.Sleep(100 * time.Millisecond)
	}
	running.Release()
	for want := range 4 {
		if got := <-order; got != want {
			t.Fatalf("job %d started, want %d", got, want)
		}
	}
}

func TestTicketHoldsTheLineOnlyWhileItIsRenewed(t *testing.T) {
	useSlots(t, "4")
	other := newTicket(Dir(), 1) // the same file a waiter of tools/heavy_slots.py writes
	short, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	if _, err := Acquire(short, 1, "job"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire before the older waiter = %v, want deadline", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(other.path(), old, old); err != nil {
		t.Fatal(err)
	}
	take(t, 1, "job").Release()
	left, err := os.ReadDir(filepath.Join(Dir(), "line"))
	if err != nil || len(left) != 0 {
		t.Fatalf("tickets left: %v, %v", left, err)
	}
}

func TestTicketOfADeadProcessIsDropped(t *testing.T) {
	useSlots(t, "4")
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	place := newTicket(Dir(), 1)
	name := strings.Replace(place.path(), "-"+strconv.Itoa(os.Getpid())+"-", "-"+strconv.Itoa(dead.Process.Pid)+"-", 1)
	if err := os.Rename(place.path(), name); err != nil {
		t.Fatal(err)
	}
	take(t, 1, "job").Release()
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the ticket of a dead process stays: %v", err)
	}
}

func TestBrokenLineFolderStopsNoJob(t *testing.T) {
	useSlots(t, "4")
	if err := os.WriteFile(filepath.Join(Dir(), "line"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	take(t, 1, "job").Release()
}

func TestRequestAboveCapacityTakesTheWholeMachine(t *testing.T) {
	useSlots(t, "2")
	slots := take(t, 9, "suite")
	defer slots.Release()
	if slots.Count() != 2 {
		t.Fatalf("held %d, want 2", slots.Count())
	}
}

func TestNestedAndDisabledCommandsDoNotWait(t *testing.T) {
	useSlots(t, "1")
	outer := take(t, 1, "outer")
	defer outer.Release()
	t.Setenv(HeldEnv, "1")
	if inner := take(t, 1, "inner"); inner.Count() != 0 {
		t.Fatal("nested command took a slot")
	}
	t.Setenv(HeldEnv, "")
	t.Setenv(DirEnv, "off")
	if free := take(t, 1, "free"); free.Count() != 0 {
		t.Fatal("disabled slots were taken")
	}
	if _, ok := CurrentUsage(); ok {
		t.Fatal("disabled slots reported usage")
	}
}
