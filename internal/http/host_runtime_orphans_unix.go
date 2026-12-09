//go:build !windows

package http

import (
	"os/exec"
	"strconv"
)

func inspectHostProcessOS(pid int) (int, string, bool) {
	out, err := exec.Command("ps", "-o", "ppid=,command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, "", false
	}
	return parseInspectOutput(string(out))
}
