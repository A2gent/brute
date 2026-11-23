package antigravitycli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPBridgeInvocationRegistersServerAndPassesTokenEnv(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	agy := filepath.Join(dir, "agy")
	if err := os.WriteFile(agy, []byte("#!/bin/sh\necho \"$@\" >> "+argsFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	revoked := 0
	client := NewClientWithOptions("", Options{
		BridgeCommand: []string{"/opt/brute", StdioBridgeSubcommand},
		MCPBridge: func(ctx context.Context, sessionID string) (string, func(), error) {
			if sessionID != "sess-1" {
				t.Fatalf("session = %q", sessionID)
			}
			return `{"mcpServers":{"a2gent":{"url":"http://127.0.0.1:1/mcp/sessions/sess-1","headers":{"Authorization":"Bearer tok"}}}}`, func() { revoked++ }, nil
		},
	})
	ctx := context.WithValue(context.Background(), "session_id", "sess-1")

	for i := 0; i < 2; i++ {
		inv := client.newMCPBridgeInvocation(ctx, agy)
		want := []string{BridgeURLEnv + "=http://127.0.0.1:1/mcp/sessions/sess-1", BridgeTokenEnv + "=tok"}
		if strings.Join(inv.env, "|") != strings.Join(want, "|") {
			t.Fatalf("env = %v", inv.env)
		}
		inv.revoke()
	}

	args, _ := os.ReadFile(argsFile)
	if got := strings.TrimSpace(string(args)); got != "mcp add a2gent -- /opt/brute mcp-stdio-bridge" {
		t.Fatalf("agy registration args = %q", got)
	}
	if revoked != 2 {
		t.Fatalf("revoked = %d", revoked)
	}
}

func TestMCPBridgeInvocationSkippedWithoutSession(t *testing.T) {
	client := NewClientWithOptions("", Options{MCPBridge: func(context.Context, string) (string, func(), error) {
		t.Fatal("hook must not run without a session")
		return "", nil, nil
	}})
	if inv := client.newMCPBridgeInvocation(context.Background(), "/missing/agy"); len(inv.env) != 0 {
		t.Fatalf("env = %v", inv.env)
	}
}

func TestStdioBridgeOfflineServesEmptyToolList(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"question"}}
`)
	var out bytes.Buffer
	if err := RunStdioBridge(context.Background(), in, &out, "", ""); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("responses = %q", out.String())
	}
	if !strings.Contains(lines[0], `"protocolVersion":"2025-06-18"`) || !strings.Contains(lines[1], `"tools":[]`) || !strings.Contains(lines[2], `"error"`) {
		t.Fatalf("unexpected responses:\n%s", out.String())
	}
}

func TestStdioBridgeForwardsToHTTPBridge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("bad token"))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var msg stdioRPC
		_ = json.Unmarshal(body, &msg)
		if !isRequest(msg) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = w.Write([]byte("{\n  \"jsonrpc\": \"2.0\", \"id\": " + string(msg.ID) + ", \"result\": {\"method\": \"" + msg.Method + "\"}\n}"))
	}))
	defer server.Close()

	in := strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/call"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
`)
	var out bytes.Buffer
	if err := RunStdioBridge(context.Background(), in, &out, server.URL, "tok"); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != `{"jsonrpc":"2.0","id":7,"result":{"method":"tools/call"}}` {
		t.Fatalf("forwarded output = %q", got)
	}

	out.Reset()
	if err := RunStdioBridge(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":8,"method":"tools/list"}`+"\n"), &out, server.URL, "wrong"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":8`) || !strings.Contains(out.String(), "401") {
		t.Fatalf("auth failure not reported as JSON-RPC error: %q", out.String())
	}
}
