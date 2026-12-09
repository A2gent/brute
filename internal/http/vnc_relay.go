package http

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"nhooyr.io/websocket"
)

// WHY: browsers cannot open raw TCP sockets, so Caesar's noVNC client reaches a
// device's VNC server through this WebSocket-to-TCP relay. Brute has no auth and
// WebSockets bypass CORS, so only Caesar origins may connect and targets are
// limited to private, loopback and Tailscale addresses.
const (
	vncRelayDefaultPort = 5900
	vncRelayDialTimeout = 10 * time.Second
	vncRelayReadLimit   = 4 << 20
)

var tailscaleCGNAT = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func (s *Server) registerVNCRoutes(r chi.Router) {
	r.Get("/vnc/ws", s.handleVNCRelay)
}

func isVNCRelayAllowedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || tailscaleCGNAT.Contains(ip)
}

func vncRelayOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" || caesarDebugModeOrigins[strings.ToLower(origin)] {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func resolveVNCRelayTargets(ctx context.Context, host string, port int) ([]string, int, string) {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return nil, http.StatusBadRequest, "host is required"
	}
	if port < 1 || port > 65535 {
		return nil, http.StatusBadRequest, "invalid port"
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, http.StatusBadGateway, "cannot resolve host"
	}
	targets := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		if !isVNCRelayAllowedIP(addr.IP) {
			return nil, http.StatusForbidden, "only LAN, Tailscale or loopback hosts are allowed"
		}
		targets = append(targets, net.JoinHostPort(addr.IP.String(), strconv.Itoa(port)))
	}
	return targets, 0, ""
}

func dialVNCRelayTarget(ctx context.Context, targets []string) (net.Conn, error) {
	var dialer net.Dialer
	errs := make([]error, 0, len(targets))
	for _, target := range targets {
		conn, err := dialer.DialContext(ctx, "tcp", target)
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (s *Server) handleVNCRelay(w http.ResponseWriter, r *http.Request) {
	if !vncRelayOriginAllowed(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return
	}
	port := vncRelayDefaultPort
	if raw := strings.TrimSpace(r.URL.Query().Get("port")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			http.Error(w, "invalid port", http.StatusBadRequest)
			return
		}
		port = parsed
	}

	dialCtx, cancelDial := context.WithTimeout(r.Context(), vncRelayDialTimeout)
	defer cancelDial()
	targets, status, msg := resolveVNCRelayTargets(dialCtx, r.URL.Query().Get("host"), port)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	tcp, err := dialVNCRelayTarget(dialCtx, targets)
	if err != nil {
		http.Error(w, "cannot connect to VNC server: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer tcp.Close()

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{"binary"}})
	if err != nil {
		return
	}
	defer ws.CloseNow()

	ctx, cancel := context.WithCancel(s.sessionRunParentContext())
	defer cancel()
	wsConn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ws.SetReadLimit(vncRelayReadLimit)

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(tcp, wsConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(wsConn, tcp)
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	cancel()
	_ = tcp.Close()
	_ = ws.CloseNow()
	<-done
	<-done
}
