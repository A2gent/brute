package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	nethttp "net/http"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	deviceAccessOK            = "ok"
	deviceAccessDenied        = "denied"
	deviceAccessUnreachable   = "unreachable"
	deviceAccessNotConfigured = "not_configured"

	deviceAccessDialTimeout = 5 * time.Second
	// WHY: ConnectTimeout=5 does not cover authentication, so the whole ssh run gets a slightly larger cap.
	deviceAccessSSHTimeout = 8 * time.Second
	deviceAccessSSHPort    = 22
)

var (
	deviceAccessHostPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,252}$`)
	deviceAccessUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)

	errDeviceAccessTargetForbidden = errors.New("only LAN, Tailscale or loopback hosts are allowed")
)

type deviceAccessRequest struct {
	Host    string `json:"host"`
	VNCHost string `json:"vnc_host,omitempty"`
	VNCPort int    `json:"vnc_port"`
	SSHUser string `json:"ssh_user"`
}

type deviceAccessResponse struct {
	VNC string `json:"vnc"`
	SSH string `json:"ssh"`
}

type deviceAccessProber struct {
	resolve func(ctx context.Context, host string, port int) ([]string, int, string)
	dial    func(ctx context.Context, targets []string) (net.Conn, error)
	runSSH  func(ctx context.Context, args []string) (stderr string, err error)
}

func newDeviceAccessProber() deviceAccessProber {
	return deviceAccessProber{resolve: resolveVNCRelayTargets, dial: dialVNCRelayTarget, runSSH: runDeviceAccessSSH}
}

func runDeviceAccessSSH(ctx context.Context, args []string) (string, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return stderr.String(), err
}

func validDeviceAccessHost(host string) bool {
	return net.ParseIP(host) != nil || deviceAccessHostPattern.MatchString(host)
}

func (req *deviceAccessRequest) normalize() error {
	req.Host = strings.Trim(strings.TrimSpace(req.Host), "[]")
	req.VNCHost = strings.Trim(strings.TrimSpace(req.VNCHost), "[]")
	req.SSHUser = strings.TrimSpace(req.SSHUser)
	if req.VNCHost == "" {
		req.VNCHost = req.Host
	}
	if req.VNCPort == 0 {
		req.VNCPort = vncRelayDefaultPort
	}
	if !validDeviceAccessHost(req.Host) || !validDeviceAccessHost(req.VNCHost) {
		return errors.New("invalid host")
	}
	if req.VNCPort < 1 || req.VNCPort > 65535 {
		return errors.New("invalid vnc_port")
	}
	if req.SSHUser != "" && !deviceAccessUserPattern.MatchString(req.SSHUser) {
		return errors.New("invalid ssh_user")
	}
	return nil
}

func deviceAccessSSHArgs(user, host string) []string {
	return []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=5",
		"-o", "StrictHostKeyChecking=accept-new",
		"-p", "22",
		"--", user + "@" + host, "true",
	}
}

func classifyDeviceAccessSSH(stderr string, err error) string {
	if err == nil {
		return deviceAccessOK
	}
	text := strings.ToLower(stderr)
	if strings.Contains(text, "permission denied") || strings.Contains(text, "too many authentication failures") {
		return deviceAccessDenied
	}
	return deviceAccessUnreachable
}

func (p deviceAccessProber) probeVNC(ctx context.Context, host string, port int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, deviceAccessDialTimeout)
	defer cancel()
	targets, status, _ := p.resolve(ctx, host, port)
	if status == nethttp.StatusForbidden {
		return "", errDeviceAccessTargetForbidden
	}
	if status != 0 {
		return deviceAccessUnreachable, nil
	}
	conn, err := p.dial(ctx, targets)
	if err != nil {
		return deviceAccessUnreachable, nil
	}
	_ = conn.Close()
	return deviceAccessOK, nil
}

func (p deviceAccessProber) probeSSH(ctx context.Context, user, host string) (string, error) {
	if user == "" {
		return deviceAccessNotConfigured, nil
	}
	ctx, cancel := context.WithTimeout(ctx, deviceAccessSSHTimeout)
	defer cancel()
	_, status, _ := p.resolve(ctx, host, deviceAccessSSHPort)
	if status == nethttp.StatusForbidden {
		return "", errDeviceAccessTargetForbidden
	}
	if status != 0 {
		return deviceAccessUnreachable, nil
	}
	return classifyDeviceAccessSSH(p.runSSH(ctx, deviceAccessSSHArgs(user, host))), nil
}

func (p deviceAccessProber) probe(ctx context.Context, req deviceAccessRequest) (deviceAccessResponse, error) {
	var (
		wg             sync.WaitGroup
		out            deviceAccessResponse
		vncErr, sshErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		out.VNC, vncErr = p.probeVNC(ctx, req.VNCHost, req.VNCPort)
	}()
	go func() {
		defer wg.Done()
		out.SSH, sshErr = p.probeSSH(ctx, req.SSHUser, req.Host)
	}()
	wg.Wait()
	return out, errors.Join(vncErr, sshErr)
}

// WHY: Brute has no auth and this endpoint opens connections, so it shares the VNC relay's origin and private-network limits.
func (s *Server) handleDeviceAccess(w nethttp.ResponseWriter, r *nethttp.Request) {
	if !vncRelayOriginAllowed(r) {
		s.errorResponse(w, nethttp.StatusForbidden, "origin not allowed")
		return
	}
	var req deviceAccessRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	if err := req.normalize(); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, err.Error())
		return
	}
	result, err := newDeviceAccessProber().probe(r.Context(), req)
	if err != nil {
		s.errorResponse(w, nethttp.StatusForbidden, errDeviceAccessTargetForbidden.Error())
		return
	}
	s.jsonResponse(w, nethttp.StatusOK, result)
}
