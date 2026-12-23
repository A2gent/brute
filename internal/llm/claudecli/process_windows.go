package claudecli

import (
	"errors"
	"os/exec"
)

func configurePersistentCommand(cmd *exec.Cmd) {}
func killPersistentCommand(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func killCommandTree(cmd *exec.Cmd, _ []int) {
	killPersistentCommand(cmd)
}

func toolProcessGroups(int, []int) ([]int, error) {
	return nil, errors.New("process groups are not supported on this platform")
}

func killProcessGroups([]int) {}

func killKnownToolGroups([]int) {}

type processGuard struct{}

func guardProcessGroup(cmd *exec.Cmd) *processGuard { return nil }
func (g *processGuard) release()                    {}
func configureOwnedCommand(cmd *exec.Cmd)           {}
