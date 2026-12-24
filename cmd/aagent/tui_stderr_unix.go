//go:build !windows

package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"sync"

	"golang.org/x/sys/unix"
)

func redirectTerminalStderr(logPath string) (restore func(), err error) {
	info, err := os.Stderr.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to inspect stderr: %w", err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return func() {}, nil
	}
	return redirectStderr(logPath)
}

func redirectStderr(logPath string) (restore func(), err error) {
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("failed to open stderr log: %w", err)
	}
	defer logFile.Close()

	savedFD, err := unix.FcntlInt(uintptr(unix.Stderr), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, fmt.Errorf("failed to save stderr: %w", err)
	}
	saved := os.NewFile(uintptr(savedFD), "terminal-stderr")

	if err := unix.Dup2(int(logFile.Fd()), unix.Stderr); err != nil {
		saved.Close()
		return nil, fmt.Errorf("failed to redirect stderr: %w", err)
	}
	_ = debug.SetCrashOutput(saved, debug.CrashOptions{})

	return sync.OnceFunc(func() {
		_ = unix.Dup2(savedFD, unix.Stderr)
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		saved.Close()
	}), nil
}
