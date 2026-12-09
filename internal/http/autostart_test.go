package http

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testAutostartManager(t *testing.T, goos string, calls *[]string) *autostartManager {
	t.Helper()
	return &autostartManager{
		goos:    goos,
		home:    t.TempDir(),
		exe:     "/opt/a2gent/brute & co",
		args:    []string{"server", "--port", "5445"},
		envPath: "/usr/bin:/bin",
		logPath: "/tmp/brute-service.log",
		run: func(name string, args ...string) (string, error) {
			*calls = append(*calls, name+" "+strings.Join(args, " "))
			if name == "systemctl" && len(args) > 1 && args[1] == "is-enabled" {
				return "enabled", nil
			}
			return "", nil
		},
	}
}

func TestAutostartDarwinWritesValidPlist(t *testing.T) {
	var calls []string
	m := testAutostartManager(t, "darwin", &calls)
	if m.status().Enabled {
		t.Fatal("expected disabled before enable")
	}
	if err := m.enable(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(m.location())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "<string>/opt/a2gent/brute &amp; co</string>") || !strings.Contains(string(data), "<string>server</string>") {
		t.Fatalf("unexpected plist:\n%s", data)
	}
	if _, err := exec.LookPath("plutil"); err == nil {
		if out, err := exec.Command("plutil", "-lint", m.location()).CombinedOutput(); err != nil {
			t.Fatalf("plist invalid: %s", out)
		}
	}
	if !m.status().Enabled {
		t.Fatal("expected enabled")
	}
	if err := m.disable(); err != nil {
		t.Fatal(err)
	}
	if m.status().Enabled {
		t.Fatal("expected disabled after disable")
	}
}

func TestAutostartLinuxEnablesUserUnit(t *testing.T) {
	var calls []string
	m := testAutostartManager(t, "linux", &calls)
	if err := m.enable(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(m.home, ".config", "systemd", "user", autostartSystemdUnit))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `ExecStart="/opt/a2gent/brute & co" server --port 5445`) {
		t.Fatalf("unexpected unit:\n%s", data)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "systemctl --user enable "+autostartSystemdUnit) {
		t.Fatalf("enable not called: %v", calls)
	}
}

func TestAutostartWindowsUsesRunKey(t *testing.T) {
	var calls []string
	m := testAutostartManager(t, "windows", &calls)
	if err := m.enable(); err != nil {
		t.Fatal(err)
	}
	want := `reg add ` + autostartWindowsKey + ` /v A2gentBrute /t REG_SZ /d "/opt/a2gent/brute & co" server --port 5445 /f`
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("calls = %v", calls)
	}
}

func TestAutostartRejectsGoRunBinary(t *testing.T) {
	var calls []string
	m := testAutostartManager(t, "darwin", &calls)
	m.exe = "/var/folders/x/go-build123/b001/exe/aagent"
	if err := m.enable(); err == nil {
		t.Fatal("expected error for go run binary")
	}
}
