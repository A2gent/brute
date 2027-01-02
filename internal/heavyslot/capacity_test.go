//go:build !windows

package heavyslot

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSetCapacityChangesAndRestoresTheTotal(t *testing.T) {
	useSlots(t, "broken")
	if usage, _ := CurrentUsage(); usage.Capacity != 0 || usage.Total != usage.Default {
		t.Fatalf("a broken file must mean the default: %+v", usage)
	}
	if err := SetCapacity(2); err != nil {
		t.Fatal(err)
	}
	if usage, _ := CurrentUsage(); usage.Capacity != 2 || usage.Total != 2 {
		t.Fatalf("usage = %+v, want 2 slots", usage)
	}
	for _, wrong := range []int{-1, maxCapacity() + 1} {
		if err := SetCapacity(wrong); err == nil {
			t.Fatalf("capacity %d was accepted", wrong)
		}
	}
	if usage, _ := CurrentUsage(); usage.Total != 2 {
		t.Fatalf("a refused value changed the total: %+v", usage)
	}
	for range 2 { // the second time there is no file
		if err := SetCapacity(0); err != nil {
			t.Fatal(err)
		}
	}
	if usage, _ := CurrentUsage(); usage.Capacity != 0 || usage.Total != usage.Default {
		t.Fatalf("usage = %+v, want the default", usage)
	}
	if left, _ := filepath.Glob(filepath.Join(Dir(), ".capacity-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestSetCapacityFailsWhenSlotsAreOff(t *testing.T) {
	t.Setenv(DirEnv, "off")
	if err := SetCapacity(2); err == nil {
		t.Fatal("capacity was accepted without slots")
	}
}

func TestUsageCountsOnlyLiveWaiters(t *testing.T) {
	useSlots(t, "2")
	newTicket(Dir(), 1)
	silent := newTicket(Dir(), 2)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(silent.path(), old, old); err != nil {
		t.Fatal(err)
	}
	if usage, _ := CurrentUsage(); usage.Waiting != 1 {
		t.Fatalf("waiting = %d, want 1", usage.Waiting)
	}
}
