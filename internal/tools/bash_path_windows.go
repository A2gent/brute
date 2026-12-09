package tools

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var errBashMissing = errors.New("bash not found: install Git for Windows (https://git-scm.com/download/win), which provides Git Bash, then restart brute")

// BashPath finds Git Bash. System32 and WindowsApps bash.exe are skipped: they
// are WSL launchers and run commands inside Linux with different paths.
func BashPath() (string, error) {
	var candidates []string
	if p, err := exec.LookPath("bash"); err == nil {
		candidates = append(candidates, p)
	}
	if git, err := exec.LookPath("git"); err == nil {
		dir := filepath.Dir(git)
		candidates = append(candidates,
			filepath.Join(filepath.Dir(dir), "bin", "bash.exe"),
			filepath.Join(filepath.Dir(filepath.Dir(dir)), "bin", "bash.exe"))
	}
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if root := os.Getenv(env); root != "" {
			candidates = append(candidates, filepath.Join(root, "Git", "bin", "bash.exe"))
		}
	}
	if root := os.Getenv("LOCALAPPDATA"); root != "" {
		candidates = append(candidates, filepath.Join(root, "Programs", "Git", "bin", "bash.exe"))
	}
	system32 := filepath.Join(os.Getenv("SystemRoot"), "System32")
	for _, c := range candidates {
		if strings.EqualFold(filepath.Dir(c), system32) || strings.Contains(strings.ToLower(c), `\windowsapps\`) {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, nil
		}
	}
	return "", errBashMissing
}
