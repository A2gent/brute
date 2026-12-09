package main

import (
	"fmt"
	"os"
	"os/exec"
)

// Windows has no exec(2): start the updated binary in our console and exit.
func execSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("restart failed, please start brute again: %w", err)
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("restart failed, please start brute again: %w", err)
	}
	os.Exit(0)
	return nil
}
