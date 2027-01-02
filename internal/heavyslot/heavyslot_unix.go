//go:build !windows

package heavyslot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const supported = true

// tryLock returns nil without an error when another process holds the lock.
func tryLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return file, nil
	}
	_ = file.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		return nil, nil
	}
	return nil, err
}

// fill locks free cores until the job has all it needs. Only the holder of queue.lock may call it.
func (s *Slots) fill(dir string, cores int, label string, taken map[int]bool) (bool, error) {
	total := capacity(dir)
	wanted := min(cores, total)
	for index := 0; index < total && len(s.files) < wanted; index++ {
		if taken[index] {
			continue
		}
		file, err := tryLock(slotPath(dir, index))
		if err != nil {
			return false, err
		}
		if file == nil {
			continue
		}
		taken[index] = true
		s.files = append(s.files, file)
		sign(file, label)
	}
	return len(s.files) >= wanted, nil
}

func sign(file *os.File, label string) {
	_ = file.Truncate(0)
	_, _ = file.WriteAt([]byte(fmt.Sprintf("%d %s\n", os.Getpid(), label)), 0)
}

// collect takes all slots at once or none while the wait is short, so a small job may pass a
// big one. After the patience it keeps the queue and every slot it gets, so it cannot starve.
func collect(ctx context.Context, dir string, cores int, label string, memory bool) (*Slots, error) {
	started := time.Now()
	slots := &Slots{}
	taken := map[int]bool{}
	var gate *os.File
	defer func() { _ = gate.Close() }()
	place := newTicket(dir, cores)
	defer place.leave()
	lacksMemory := false
	for {
		var err error
		place.renew(lacksMemory)
		if gate == nil {
			gate, err = tryLock(filepath.Join(dir, "queue.lock"))
		}
		full, first := false, true
		if err == nil && gate != nil {
			first = place.isFirst(len(slots.files), memory && memoryFloor() > 0)
			if !first || hookWaits(dir) {
				slots.Release()
				clear(taken)
				if !first { // let the older one in before the slow look at the memory
					_ = gate.Close()
					gate = nil
				}
			} else {
				full, err = slots.fill(dir, cores, label, taken)
			}
		}
		waited := time.Since(started)
		allowed := full
		if err == nil && full && memory {
			allowed, err = slots.memoryAllows(dir, waited)
		}
		if err == nil && allowed {
			for _, file := range slots.files {
				sign(file, label)
			}
			return slots, nil
		}
		if err == nil && (gate != nil || !first) {
			lacksMemory = full || memory && waited < memoryPatience && availableMB() < memoryFloor()
			if gate != nil && (lacksMemory || waited < patience) {
				slots.Release()
				clear(taken)
				_ = gate.Close()
				gate = nil
			}
		}
		if err == nil {
			err = wait(ctx)
		}
		if err != nil {
			slots.Release()
			return nil, err
		}
	}
}

func hookWaits(dir string) bool {
	label, info := holder(filepath.Join(dir, "hook.lock"))
	return info != nil && strings.Contains(label, " waiting: ")
}

func heldSlot(dir string, index int) (string, os.FileInfo) {
	return holder(slotPath(dir, index))
}

func holder(path string) (string, os.FileInfo) {
	file, err := os.Open(path)
	if err != nil {
		return "", nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil {
		return "", nil
	}
	buffer := make([]byte, 300)
	n, _ := file.ReadAt(buffer, 0)
	label := strings.TrimSpace(string(buffer[:n]))
	if label == "" {
		label = "unknown"
	}
	return label, info
}

// CurrentUsage reads which slots are held. It never blocks a waiter for longer than one poll.
func CurrentUsage() (Usage, bool) {
	dir := Dir()
	if dir == "" {
		return Usage{}, false
	}
	usage := Usage{
		Total:    capacity(dir),
		Waiting:  waiterCount(dir),
		Capacity: configuredCapacity(dir),
		Default:  defaultCapacity(),
		Max:      maxCapacity(),
		Holders:  []Holder{},
	}
	cores := map[string]int{}
	for index := 0; index < usage.Total; index++ {
		if label, info := heldSlot(dir, index); info != nil {
			cores[label]++
			usage.Used++
		}
	}
	for label, count := range cores {
		usage.Holders = append(usage.Holders, Holder{Label: label, Cores: count})
	}
	sort.Slice(usage.Holders, func(i, j int) bool {
		a, b := usage.Holders[i], usage.Holders[j]
		return a.Cores > b.Cores || a.Cores == b.Cores && a.Label < b.Label
	})
	return usage, true
}
