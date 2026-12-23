//go:build !windows

package heavyslot

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	hookEnv       = "GIT_INDEX_FILE"
	memoryFloorMB = 3072.0
	growthMB      = 1024.0
	growthWindow  = 30 * time.Second
)

var (
	memoryPatience = 2 * time.Minute
	forcedGap      = 30 * time.Second
	availableMB    = readAvailableMB

	vmPageSize = regexp.MustCompile(`page size of (\d+)`)
	vmPages    = regexp.MustCompile(`(?m)^"?([^":\n]+)"?:\s+(\d+)\.`)
)

func readAvailableMB() float64 {
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		if free, ok := parseMeminfo(string(raw)); ok {
			return free
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "vm_stat").Output(); err == nil {
		if free, ok := parseVMStat(string(out)); ok {
			return free
		}
	}
	return math.Inf(1)
}

func parseMeminfo(report string) (float64, bool) {
	for _, line := range strings.Split(report, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "MemAvailable:" {
			kilobytes, err := strconv.ParseFloat(fields[1], 64)
			return kilobytes / 1024, err == nil
		}
	}
	return 0, false
}

func parseVMStat(report string) (float64, bool) {
	size := vmPageSize.FindStringSubmatch(report)
	if size == nil {
		return 0, false
	}
	pageBytes, err := strconv.ParseFloat(size[1], 64)
	if err != nil {
		return 0, false
	}
	pages := map[string]float64{}
	for _, match := range vmPages.FindAllStringSubmatch(report, -1) {
		if count, err := strconv.ParseFloat(match[2], 64); err == nil {
			pages[match[1]] = count
		}
	}
	total := 0.0
	for _, name := range []string{"Pages free", "File-backed pages", "Pages purgeable"} {
		count, ok := pages[name]
		if !ok {
			return 0, false
		}
		total += count
	}
	return total * pageBytes / (1 << 20), true
}

func memoryFloor() float64 {
	if floor, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(MemoryEnv)), 64); err == nil {
		return floor
	}
	if _, inHook := os.LookupEnv(hookEnv); inHook {
		return 0
	}
	return memoryFloorMB
}

func (s *Slots) owns(info os.FileInfo) bool {
	for _, file := range s.files {
		if own, err := file.Stat(); err == nil && os.SameFile(own, info) {
			return true
		}
	}
	return false
}

func (s *Slots) memoryAllows(dir string, waited time.Duration) (bool, error) {
	floor := memoryFloor()
	if floor <= 0 {
		return true, nil
	}
	others := map[string]time.Duration{}
	for index := 0; index < capacity(dir); index++ {
		if label, info := heldSlot(dir, index); info != nil && !s.owns(info) {
			others[label] = time.Since(info.ModTime())
		}
	}
	needed := floor
	for _, age := range others {
		if age >= 0 && age < growthWindow {
			needed += growthMB
		}
	}
	if len(others) == 0 || availableMB() >= needed {
		return true, nil
	}
	if waited < memoryPatience {
		return false, nil
	}
	stamp := filepath.Join(dir, "low-memory-start")
	if info, err := os.Stat(stamp); err == nil {
		if age := time.Since(info.ModTime()); age >= 0 && age < forcedGap {
			return false, nil
		}
	}
	if err := os.WriteFile(stamp, nil, 0o644); err != nil {
		return false, err
	}
	now := time.Now()
	return true, os.Chtimes(stamp, now, now)
}
