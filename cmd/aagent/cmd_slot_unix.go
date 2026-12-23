//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// configureSlotCommand stops the whole process group, so children never outlive the slot.
func configureSlotCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
