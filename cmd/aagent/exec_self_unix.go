//go:build !windows

package main

import (
	"fmt"
	"os"
	"syscall"
)

func execSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("restart failed, please start brute again: %w", err)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
		return fmt.Errorf("restart failed, please start brute again: %w", err)
	}
	return nil
}
