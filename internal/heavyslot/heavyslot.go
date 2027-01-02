// Package heavyslot shares CPU cores between heavy commands of every session on this machine.
//
// A command takes one slot per core it needs and waits while the machine is full. Slots are
// flock files, so the kernel frees them when the holder dies. Project tools may implement the
// same protocol without Brute (rebel-reval: tools/heavy_slots.py); keep both sides equal:
//
//	<dir>/queue.lock     held while collecting slots, so only one waiter collects at a time.
//	                     For its first minutes a waiter takes all its slots at once or none and
//	                     frees this lock, so a small job may pass a big one; then it keeps both
//	<dir>/hook.lock      held by one urgent job of a commit hook from its wait to its end; " waiting: "
//	                     in the text means it still waits. It takes one slot without queue.lock, and
//	                     meanwhile the holder of queue.lock gives back its slots and takes none.
//	                     Brute starts no such job, it only makes way
//	<dir>/line/<start>-* ticket of a waiter: 20 digits of its start in ns, inside the cores it needs
//	                     and "memory" while it lacks memory. The name goes on with the PID. A waiter
//	                     renews it at every poll; one not renewed for 10 s or of a dead process does
//	                     not count. The oldest goes first: a younger job
//	                     passes only an older one that lacks memory, or lacks cores in its first minutes
//	<dir>/core-NN.lock   one exclusive lock per core; the text inside names the holder
//	<dir>/capacity       optional number of slots; default is the core count minus 4
//	<dir>/low-memory-start   stamp of the last start in spite of low memory, one per 30 s
//
// AcquireWithMemory also waits, 2 minutes at most, while other jobs run and free memory is below
// MemoryEnv plus 1 GB per job younger than 30 s. It never keeps queue.lock or slots for that.
// Use Acquire in a caller that holds another lock; inside a git hook the memory floor is 0.
package heavyslot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// DirEnv overrides the slot folder; "off" disables slots.
	DirEnv = "A2GENT_HEAVY_SLOTS_DIR"
	// HeldEnv is set for children: a nested command must not wait for its own parent.
	HeldEnv = "A2GENT_HEAVY_SLOT_HELD"
	// MemoryEnv overrides the free memory floor in MB (default 3072); 0 disables it.
	MemoryEnv = "A2GENT_HEAVY_MEMORY_FLOOR_MB"

	reservedCores = 4
	pollInterval  = 500 * time.Millisecond
)

// patience is how long a waiter lets smaller jobs pass before it keeps what it gets.
var patience = 2 * time.Minute

var jobCount atomic.Int64

// Slots are held until Release. A nil or empty value holds nothing.
type Slots struct {
	files []*os.File
}

// Count returns the number of held cores, 0 when slots are off or held by a parent command.
func (s *Slots) Count() int {
	if s == nil {
		return 0
	}
	return len(s.files)
}

// Release frees the slots. It is safe to call twice.
func (s *Slots) Release() {
	if s == nil {
		return
	}
	for _, file := range s.files {
		_ = file.Close()
	}
	s.files = nil
}

// Holder is one running heavy command.
type Holder struct {
	Label string `json:"label"`
	Cores int    `json:"cores"`
}

// Usage describes the slots at one moment.
type Usage struct {
	Total   int `json:"total"`
	Used    int `json:"used"`
	Waiting int `json:"waiting"` // commands in the line
	// Capacity is the configured total, 0 when Total is Default. Max is the largest allowed one.
	Capacity int      `json:"capacity"`
	Default  int      `json:"default"`
	Max      int      `json:"max"`
	Holders  []Holder `json:"holders"`
}

// Dir returns the slot folder, or "" when slots are off or unsupported here.
func Dir() string {
	value := os.Getenv(DirEnv)
	if !supported || value == "off" {
		return ""
	}
	if value != "" {
		return value
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "aagent", "heavy-slots")
}

func capacity(dir string) int {
	if configured := configuredCapacity(dir); configured > 0 {
		return configured
	}
	return defaultCapacity()
}

func defaultCapacity() int { return max(2, runtime.NumCPU()-reservedCores) }

func maxCapacity() int { return max(2, runtime.NumCPU()) }

// configuredCapacity returns 0 when the file is missing or broken.
func configuredCapacity(dir string) int {
	if raw, err := os.ReadFile(filepath.Join(dir, "capacity")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// CheckCapacity tells whether SetCapacity would accept total.
func CheckCapacity(total int) error {
	if Dir() == "" {
		return errors.New("heavy slots are off on this machine")
	}
	if total < 0 || total > maxCapacity() {
		return fmt.Errorf("heavy slots must be between 0 and %d", maxCapacity())
	}
	return nil
}

// SetCapacity changes the number of slots for every tool on this machine; 0 restores the default.
// Waiters see it at their next poll. Running commands keep their slots.
func SetCapacity(total int) error {
	if err := CheckCapacity(total); err != nil {
		return err
	}
	dir := Dir()
	path := filepath.Join(dir, "capacity")
	if total == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Rename, so no waiter reads a half-written number.
	file, err := os.CreateTemp(dir, ".capacity-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(strconv.Itoa(total) + "\n")
	if err = errors.Join(err, file.Chmod(0o644), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// Acquire waits until `cores` slots are free or ctx ends. A request above the capacity takes
// the whole machine instead of waiting forever.
func Acquire(ctx context.Context, cores int, label string) (*Slots, error) {
	return acquire(ctx, cores, label, false)
}

// AcquireWithMemory is Acquire that also waits for free memory. The caller must hold no other lock.
func AcquireWithMemory(ctx context.Context, cores int, label string) (*Slots, error) {
	return acquire(ctx, cores, label, true)
}

func acquire(ctx context.Context, cores int, label string, memory bool) (*Slots, error) {
	dir := Dir()
	if dir == "" || os.Getenv(HeldEnv) != "" {
		return &Slots{}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if number := jobCount.Add(1); number > 1 {
		label += " #" + strconv.FormatInt(number, 10)
	}
	return collect(ctx, dir, max(1, cores), label, memory)
}

func wait(ctx context.Context) error {
	timer := time.NewTimer(pollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func slotPath(dir string, index int) string {
	name := strconv.Itoa(index)
	if index < 10 {
		name = "0" + name
	}
	return filepath.Join(dir, "core-"+name+".lock")
}
