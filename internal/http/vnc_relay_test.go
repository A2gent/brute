package http

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

func TestVNCRelayPipesBytesBothWays(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("RFB 003.008\n"))
		_, _ = io.Copy(conn, conn)
	}()

	srv := httptest.NewServer(http.HandlerFunc((&Server{}).handleVNCRelay))
	defer srv.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/vnc/ws?host=127.0.0.1&port=" + strconv.Itoa(port)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	_, greeting, err := ws.Read(ctx)
	if err != nil || string(greeting) != "RFB 003.008\n" {
		t.Fatalf("greeting = %q, err = %v", greeting, err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_, echo, err := ws.Read(ctx)
	if err != nil || string(echo) != "ping" {
		t.Fatalf("echo = %q, err = %v", echo, err)
	}
}

func TestVNCRelayRejectsPublicAndInvalidTargets(t *testing.T) {
	cases := map[string]int{
		"/vnc/ws?host=8.8.8.8":            http.StatusForbidden,
		"/vnc/ws?host=":                   http.StatusBadRequest,
		"/vnc/ws?host=127.0.0.1&port=0":   http.StatusBadRequest,
		"/vnc/ws?host=127.0.0.1&port=abc": http.StatusBadRequest,
		"/vnc/ws?host=127.0.0.1&port=1":   http.StatusBadGateway,
	}
	for path, want := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Upgrade", "websocket")
		(&Server{}).handleVNCRelay(rec, req)
		if rec.Code != want {
			t.Errorf("%s: status = %d, want %d", path, rec.Code, want)
		}
	}
}

func TestVNCRelayRejectsForeignOriginsBeforeDialing(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/vnc/ws?host=127.0.0.1&port=1", nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Origin", "https://evil.example")
	(&Server{}).handleVNCRelay(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&Server{}).handleVNCRelay(rec, httptest.NewRequest(http.MethodGet, "/vnc/ws?host=127.0.0.1", nil))
	if rec.Code != http.StatusUpgradeRequired {
		t.Fatalf("plain GET status = %d, want 426", rec.Code)
	}
}

func TestVNCRelayAllowsTailscaleAddresses(t *testing.T) {
	if !isVNCRelayAllowedIP(net.ParseIP("100.101.102.103")) {
		t.Fatal("tailscale address should be allowed")
	}
	for _, ip := range []string{"100.200.1.1", "169.254.169.254", "8.8.8.8"} {
		if isVNCRelayAllowedIP(net.ParseIP(ip)) {
			t.Fatalf("%s should be rejected", ip)
		}
	}
}
