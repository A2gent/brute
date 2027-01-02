//go:build !windows

package heavyslot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	ticketFresh = 10 * time.Second
	ticketLost  = 5 * time.Minute
)

// ticket is the place of one waiter in the line.
type ticket struct {
	dir, name string
	cores     int
}

func newTicket(dir string, cores int) *ticket {
	name := fmt.Sprintf("%020d-%d-%d", time.Now().UnixNano(), os.Getpid(), jobCount.Load())
	place := &ticket{dir: dir, name: name, cores: cores}
	place.renew(false)
	return place
}

func (t *ticket) path() string { return filepath.Join(t.dir, "line", t.name) }

// renew ignores errors: the line only keeps the order, so a ticket that cannot be written must not
// stop the job. The length never changes and nothing is truncated, so no reader sees an empty ticket.
func (t *ticket) renew(lacksMemory bool) {
	need := ""
	if lacksMemory {
		need = "memory"
	}
	_ = os.Mkdir(filepath.Join(t.dir, "line"), 0o755)
	file, err := os.OpenFile(t.path(), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.WriteAt(fmt.Appendf(nil, "%4d %-6s\n", t.cores, need), 0)
}

func (t *ticket) leave() { _ = os.Remove(t.path()) }

func ownerAlive(name string) bool {
	parts := strings.Split(name, "-")
	if len(parts) < 2 {
		return true
	}
	pid, err := strconv.Atoi(parts[1])
	return err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// waiterCount counts the live tickets. It removes nothing, so anyone may ask.
func waiterCount(dir string) int {
	entries, err := os.ReadDir(filepath.Join(dir, "line"))
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()).Abs() <= ticketFresh && ownerAlive(entry.Name()) {
			count++
		}
	}
	return count
}

// isFirst tells whether no older waiter must go before this one. Only the holder of queue.lock may ask.
func (t *ticket) isFirst(held int, memory bool) bool {
	entries, err := os.ReadDir(filepath.Join(t.dir, "line"))
	if err != nil {
		return true
	}
	total, free := capacity(t.dir), -1
	for _, entry := range entries {
		if entry.Name() >= t.name {
			break // ReadDir sorts by name
		}
		path := filepath.Join(t.dir, "line", entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		silent := time.Since(info.ModTime())
		gone := silent > ticketLost || !ownerAlive(entry.Name())
		if gone {
			_ = os.Remove(path)
		}
		if gone || silent.Abs() > ticketFresh {
			continue
		}
		raw, _ := os.ReadFile(path)
		words := strings.Fields(string(raw))
		if len(words) == 0 || len(entry.Name()) < 20 {
			continue // it left, or it writes its ticket right now
		}
		cores, coresErr := strconv.Atoi(words[0])
		started, startErr := strconv.ParseInt(entry.Name()[:20], 10, 64)
		if coresErr != nil || startErr != nil {
			continue
		}
		if free < 0 {
			free = held + total
			for index := 0; index < total; index++ {
				if _, slot := heldSlot(t.dir, index); slot != nil {
					free--
				}
			}
		}
		fits := min(cores, total) <= free
		if len(words) > 1 && words[1] == "memory" {
			if fits && memory {
				return false
			}
		} else if fits || time.Since(time.Unix(0, started)) >= patience {
			return false
		}
	}
	return true
}
