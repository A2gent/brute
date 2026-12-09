package http

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	autostartLabel       = "com.a2gent.brute"
	autostartSystemdUnit = "a2gent-brute.service"
	autostartWindowsKey  = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	autostartWindowsName = "A2gentBrute"
)

type autostartStatus struct {
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	Platform  string `json:"platform"`
	Method    string `json:"method,omitempty"`
	Location  string `json:"location,omitempty"`
	Command   string `json:"command,omitempty"`
	Error     string `json:"error,omitempty"`
}

type autostartManager struct {
	goos    string
	home    string
	exe     string
	args    []string
	envPath string
	logPath string
	run     func(name string, args ...string) (string, error)
}

func runAutostartCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil && text != "" {
		err = fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, text)
	}
	return text, err
}

func (s *Server) autostartManager() (*autostartManager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	logPath := ""
	if s.config != nil && strings.TrimSpace(s.config.DataPath) != "" {
		logPath = filepath.Join(s.config.DataPath, "logs", "brute-service.log")
	}
	return &autostartManager{
		goos:    runtime.GOOS,
		home:    home,
		exe:     exe,
		args:    []string{"server", "--port", strconv.Itoa(s.Port())},
		envPath: os.Getenv("PATH"),
		logPath: logPath,
		run:     runAutostartCommand,
	}, nil
}

func (m *autostartManager) location() string {
	switch m.goos {
	case "darwin":
		return filepath.Join(m.home, "Library", "LaunchAgents", autostartLabel+".plist")
	case "linux":
		return filepath.Join(m.home, ".config", "systemd", "user", autostartSystemdUnit)
	case "windows":
		return autostartWindowsKey + `\` + autostartWindowsName
	}
	return ""
}

func (m *autostartManager) method() string {
	switch m.goos {
	case "darwin":
		return "launchd LaunchAgent"
	case "linux":
		return "systemd user service"
	case "windows":
		return "Registry Run key"
	}
	return ""
}

func (m *autostartManager) commandLine() string {
	parts := []string{`"` + m.exe + `"`}
	parts = append(parts, m.args...)
	return strings.Join(parts, " ")
}

func (m *autostartManager) status() autostartStatus {
	st := autostartStatus{Platform: m.goos, Method: m.method(), Location: m.location(), Command: m.commandLine()}
	switch m.goos {
	case "darwin":
		st.Supported = true
		_, err := os.Stat(st.Location)
		st.Enabled = err == nil
	case "linux":
		st.Supported = true
		out, _ := m.run("systemctl", "--user", "is-enabled", autostartSystemdUnit)
		st.Enabled = strings.TrimSpace(out) == "enabled"
	case "windows":
		st.Supported = true
		_, err := m.run("reg", "query", autostartWindowsKey, "/v", autostartWindowsName)
		st.Enabled = err == nil
	}
	return st
}

func (m *autostartManager) enable() error {
	if strings.Contains(m.exe, "go-build") {
		return errors.New("brute is running from a temporary `go run` build; install it first (just install) and start the installed binary")
	}
	switch m.goos {
	case "darwin":
		path := m.location()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(m.launchdPlist()), 0o644); err != nil {
			return err
		}
		if _, err := m.run("plutil", "-lint", path); err != nil {
			_ = os.Remove(path)
			return err
		}
		return nil
	case "linux":
		path := m.location()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(m.systemdUnit()), 0o644); err != nil {
			return err
		}
		if _, err := m.run("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		_, err := m.run("systemctl", "--user", "enable", autostartSystemdUnit)
		return err
	case "windows":
		_, err := m.run("reg", "add", autostartWindowsKey, "/v", autostartWindowsName, "/t", "REG_SZ", "/d", m.commandLine(), "/f")
		return err
	}
	return fmt.Errorf("autostart is not supported on %s", m.goos)
}

func (m *autostartManager) disable() error {
	switch m.goos {
	case "darwin":
		if err := os.Remove(m.location()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case "linux":
		if _, err := m.run("systemctl", "--user", "disable", autostartSystemdUnit); err != nil && m.status().Enabled {
			return err
		}
		if err := os.Remove(m.location()); err != nil && !os.IsNotExist(err) {
			return err
		}
		_, _ = m.run("systemctl", "--user", "daemon-reload")
		return nil
	case "windows":
		if !m.status().Enabled {
			return nil
		}
		_, err := m.run("reg", "delete", autostartWindowsKey, "/v", autostartWindowsName, "/f")
		return err
	}
	return fmt.Errorf("autostart is not supported on %s", m.goos)
}

func xmlEscape(value string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(value))
	return b.String()
}

func (m *autostartManager) launchdPlist() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + autostartLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, arg := range append([]string{m.exe}, m.args...) {
		b.WriteString("\t\t<string>" + xmlEscape(arg) + "</string>\n")
	}
	b.WriteString(`	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>WorkingDirectory</key>
	<string>` + xmlEscape(m.home) + `</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>` + xmlEscape(m.envPath) + `</string>
	</dict>
`)
	if m.logPath != "" {
		b.WriteString("\t<key>StandardOutPath</key>\n\t<string>" + xmlEscape(m.logPath) + "</string>\n")
		b.WriteString("\t<key>StandardErrorPath</key>\n\t<string>" + xmlEscape(m.logPath) + "</string>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func (m *autostartManager) systemdUnit() string {
	return fmt.Sprintf(`[Unit]
Description=A2gent Brute agent
After=network-online.target

[Service]
ExecStart=%s
WorkingDirectory=%s
Environment=%s
Restart=on-failure

[Install]
WantedBy=default.target
`, m.commandLine(), m.home, strconv.Quote("PATH="+m.envPath))
}

func (s *Server) handleGetAutostart(w http.ResponseWriter, r *http.Request) {
	m, err := s.autostartManager()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, m.status())
}

func (s *Server) handleUpdateAutostart(w http.ResponseWriter, r *http.Request) {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		s.errorResponse(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	m, err := s.autostartManager()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.Enabled {
		err = m.enable()
	} else {
		err = m.disable()
	}
	st := m.status()
	if err != nil {
		st.Error = err.Error()
	}
	s.jsonResponse(w, http.StatusOK, st)
}
