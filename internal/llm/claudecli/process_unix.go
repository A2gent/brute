//go:build !windows

package claudecli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	exitedCLI          = -1
	processListTimeout = 500 * time.Millisecond
)

func configurePersistentCommand(cmd *exec.Cmd) {
	// Native tools and any stdio MCP children must not survive cancellation.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killPersistentCommand(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func killCommandTree(cmd *exec.Cmd, known []int) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGSTOP)
	groups, err := toolProcessGroups(pid, known)
	if err != nil {
		groups = known
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	killProcessGroups(groups)
}

func killKnownToolGroups(known []int) {
	if len(known) == 0 {
		return
	}
	groups, err := toolProcessGroups(exitedCLI, known)
	if err != nil {
		groups = known
	}
	killProcessGroups(groups)
}

func toolProcessGroups(cliPID int, known []int) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), processListTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,pgid=,stat=").Output()
	if err != nil {
		return nil, err
	}
	children := make(map[int][]int)
	groupOf := make(map[int]int)
	zombie := make(map[int]bool)
	liveGroups := make(map[int]bool)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 4 {
			return nil, fmt.Errorf("unexpected ps line %q", line)
		}
		pid, errPID := strconv.Atoi(fields[0])
		ppid, errPPID := strconv.Atoi(fields[1])
		pgid, errPGID := strconv.Atoi(fields[2])
		if err := errors.Join(errPID, errPPID, errPGID); err != nil {
			return nil, err
		}
		children[ppid] = append(children[ppid], pid)
		groupOf[pid] = pgid
		zombie[pid] = strings.HasPrefix(fields[3], "Z")
		if !zombie[pid] {
			liveGroups[pgid] = true
		}
	}
	candidates := make(map[int]bool)
	seen := map[int]bool{cliPID: true}
	queue := []int{cliPID}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, child := range children[parent] {
			if seen[child] {
				continue
			}
			seen[child] = true
			queue = append(queue, child)
			if !zombie[child] {
				candidates[groupOf[child]] = true
			}
		}
	}
	for _, pgid := range known {
		if liveGroups[pgid] {
			candidates[pgid] = true
		}
	}
	self := syscall.Getpgrp()
	result := make([]int, 0, len(candidates))
	for pgid := range candidates {
		if pgid > 1 && pgid != cliPID && pgid != self {
			result = append(result, pgid)
		}
	}
	sort.Ints(result)
	return result, nil
}

func killProcessGroups(groups []int) {
	for _, pgid := range groups {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

// parentDeathGuardScript blocks on a pipe only this host holds open. Any host
// exit (SIGKILL, crash, unhandled SIGHUP) closes it, and the guard stops the
// CLI's process group. SIGTERM first so the CLI can stop the tool shells it
// started in their own groups; SIGKILL after a grace period.
const parentDeathGuardScript = `read -r _; kill -s TERM -- -"$0" 2>/dev/null; sleep 5; kill -s KILL -- -"$0" 2>/dev/null`

type processGuard struct {
	helper *exec.Cmd
	pipe   *os.File
	once   sync.Once
}

// guardProcessGroup stops cmd's process group (see configurePersistentCommand)
// when this host dies without closing it. macOS has no Pdeathsig, and orphaned
// CLIs otherwise keep running tools for sessions the restarted host shows idle.
func guardProcessGroup(cmd *exec.Cmd) *processGuard {
	if cmd.Process == nil {
		return nil
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil
	}
	defer r.Close()
	helper := exec.Command("/bin/sh", "-c", parentDeathGuardScript, strconv.Itoa(cmd.Process.Pid))
	helper.Stdin = r
	// Own group: terminal signals aimed at the host must not stop the guard early.
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := helper.Start(); err != nil {
		_ = w.Close()
		return nil
	}
	return &processGuard{helper: helper, pipe: w}
}

// release disarms the guard once the host has stopped the CLI itself. Kill the
// helper before closing the pipe so it never signals a recycled process group.
func (g *processGuard) release() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		_ = g.helper.Process.Kill()
		_ = g.helper.Wait()
		_ = g.pipe.Close()
	})
}

// configureOwnedCommand gives a context-bound CLI its own process group, so
// cancellation and the parent-death guard reach its tool children too.
func configureOwnedCommand(cmd *exec.Cmd) {
	configurePersistentCommand(cmd)
	cmd.Cancel = func() error {
		killCommandTree(cmd, nil)
		return nil
	}
}
