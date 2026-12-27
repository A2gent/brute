package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	nethttp "net/http"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"
)

const deviceSSHBrowseTimeout = 10 * time.Second

type deviceSSHBrowseRequest struct {
	Host    string `json:"host"`
	SSHUser string `json:"ssh_user"`
	Path    string `json:"path,omitempty"`
}

type deviceSSHBrowseResponse struct {
	Path    string          `json:"path"`
	Entries []MindTreeEntry `json:"entries"`
}

type deviceSSHBrowseOutput struct {
	stdout   string
	stderr   string
	exitCode int
	err      error
}

type deviceSSHBrowser struct {
	resolve func(ctx context.Context, host string, port int) ([]string, int, string)
	runSSH  func(ctx context.Context, args []string, stdin string) deviceSSHBrowseOutput
}

func newDeviceSSHBrowser() deviceSSHBrowser {
	return deviceSSHBrowser{resolve: resolveVNCRelayTargets, runSSH: runDeviceSSHBrowse}
}

func runDeviceSSHBrowse(ctx context.Context, args []string, stdin string) deviceSSHBrowseOutput {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return deviceSSHBrowseOutput{
		stdout:   stdout.String(),
		stderr:   stderr.String(),
		exitCode: exitCode,
		err:      err,
	}
}

func (req *deviceSSHBrowseRequest) normalize() error {
	req.Host = strings.Trim(strings.TrimSpace(req.Host), "[]")
	req.SSHUser = strings.TrimSpace(req.SSHUser)
	req.Path = strings.TrimSpace(req.Path)
	if !validDeviceAccessHost(req.Host) {
		return errors.New("invalid host")
	}
	if req.SSHUser == "" || !deviceAccessUserPattern.MatchString(req.SSHUser) {
		return errors.New("valid ssh_user is required")
	}
	if strings.ContainsAny(req.Path, "\x00\r\n") {
		return errors.New("invalid path")
	}
	return nil
}

func deviceSSHBrowseArgs(user, host string) []string {
	return []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=5",
		"-o", "StrictHostKeyChecking=accept-new",
		"-p", "22",
		"--", user + "@" + host, "sh", "-s",
	}
}

// WHY: running `sh -s` with the script on stdin avoids remote login-shell quoting differences (fish, zsh, tcsh, bash).
func buildDeviceSSHBrowseScript(targetPath string) string {
	escaped := strings.ReplaceAll(targetPath, "'", `'\''`)
	return "target='" + escaped + "'\n" +
		"[ -n \"$target\" ] || target=\"$HOME\"\n" +
		"cd -- \"$target\" 2>/dev/null || exit 2\n" +
		"pwd -P\n" +
		"for d in * .*; do\n" +
		"  [ \"$d\" = \".\" ] || [ \"$d\" = \"..\" ] && continue\n" +
		"  if [ -d \"$d\" ]; then printf '%s\\n' \"$d\"; fi\n" +
		"done\n" +
		"exit 0\n"
}

func parseDeviceSSHBrowseStdout(stdout string) (deviceSSHBrowseResponse, error) {
	lines := strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n")
	resolvedPath := ""
	idx := 0
	for idx < len(lines) {
		trimmed := strings.TrimSpace(lines[idx])
		idx++
		if trimmed != "" {
			resolvedPath = trimmed
			break
		}
	}
	if resolvedPath == "" {
		return deviceSSHBrowseResponse{}, errors.New("remote host returned empty directory path")
	}

	entries := make([]MindTreeEntry, 0)
	seen := make(map[string]struct{})
	for ; idx < len(lines); idx++ {
		name := strings.TrimSpace(lines[idx])
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		entries = append(entries, MindTreeEntry{
			Name:     name,
			Path:     path.Join(resolvedPath, name),
			Type:     "directory",
			HasChild: true,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return deviceSSHBrowseResponse{Path: resolvedPath, Entries: entries}, nil
}

func (b deviceSSHBrowser) browse(ctx context.Context, req deviceSSHBrowseRequest) (deviceSSHBrowseResponse, int, error) {
	ctx, cancel := context.WithTimeout(ctx, deviceSSHBrowseTimeout)
	defer cancel()
	_, status, _ := b.resolve(ctx, req.Host, deviceAccessSSHPort)
	if status == nethttp.StatusForbidden {
		return deviceSSHBrowseResponse{}, nethttp.StatusForbidden, errDeviceAccessTargetForbidden
	}
	if status != 0 {
		return deviceSSHBrowseResponse{}, nethttp.StatusBadGateway, errors.New("device host could not be resolved")
	}

	out := b.runSSH(ctx, deviceSSHBrowseArgs(req.SSHUser, req.Host), buildDeviceSSHBrowseScript(req.Path))
	if out.err != nil {
		if out.exitCode == 2 {
			return deviceSSHBrowseResponse{}, nethttp.StatusBadRequest, errors.New("directory not found or inaccessible")
		}
		stderrLower := strings.ToLower(out.stderr)
		if strings.Contains(stderrLower, "permission denied") || strings.Contains(stderrLower, "too many authentication failures") {
			return deviceSSHBrowseResponse{}, nethttp.StatusForbidden, errors.New("SSH permission denied")
		}
		msg := strings.TrimSpace(out.stderr)
		if msg == "" {
			msg = out.err.Error()
		}
		return deviceSSHBrowseResponse{}, nethttp.StatusBadGateway, errors.New("SSH failed: " + msg)
	}

	resp, err := parseDeviceSSHBrowseStdout(out.stdout)
	if err != nil {
		return deviceSSHBrowseResponse{}, nethttp.StatusBadGateway, err
	}
	return resp, nethttp.StatusOK, nil
}

// WHY: shares the VNC relay origin and private-network limits because Brute has no auth and opens outbound SSH connections.
func (s *Server) handleDeviceSSHBrowse(w nethttp.ResponseWriter, r *nethttp.Request) {
	if !vncRelayOriginAllowed(r) {
		s.errorResponse(w, nethttp.StatusForbidden, "origin not allowed")
		return
	}
	var req deviceSSHBrowseRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	if err := req.normalize(); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, err.Error())
		return
	}
	resp, status, err := newDeviceSSHBrowser().browse(r.Context(), req)
	if err != nil {
		s.errorResponse(w, status, err.Error())
		return
	}
	s.jsonResponse(w, nethttp.StatusOK, resp)
}
