package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/tools"
)

func mintTurnGateMCPBridgeToken(t *testing.T, server *Server, ctx context.Context, sessionID string) (string, func()) {
	t.Helper()
	cfg, revoke, err := server.claudecliMCPBridgeHook(ctx, sessionID)
	if err != nil {
		t.Fatalf("hook: %v", err)
	}
	if revoke == nil || cfg == "" {
		t.Fatal("expected bridge config and revoke callback")
	}
	var config struct {
		Servers map[string]struct {
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(cfg), &config); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(config.Servers["a2gent"].Headers["Authorization"], "Bearer "), revoke
}

func registerTurnGateBlockingTool(s *Server, name string) <-chan struct{} {
	started := make(chan struct{}, 4)
	s.toolManager.Register(&bridgeDelegationProbe{name: name, execute: func(ctx context.Context, _ json.RawMessage) (*tools.Result, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	return started
}

func registerTurnGateEchoTool(s *Server, name string) {
	s.toolManager.Register(&bridgeDelegationProbe{name: name, execute: func(context.Context, json.RawMessage) (*tools.Result, error) {
		return &tools.Result{Success: true, Output: "echo"}, nil
	}})
}

func turnGateToolCallRequest(t *testing.T, id int, sessionID, token, name string) *http.Request {
	t.Helper()
	return newMCPBridgeRequest(t, sessionID, token, mcpBridgeRPC(t, id, "tools/call", map[string]interface{}{"name": name, "arguments": map[string]interface{}{}}))
}

func serveTurnGateBridgeAsync(server *Server, req *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, req)
		done <- rec
	}()
	return done
}

func awaitTurnGateBridgeResponse(t *testing.T, done <-chan *httptest.ResponseRecorder) mcpBridgeTestResponse {
	t.Helper()
	select {
	case rec := <-done:
		var resp mcpBridgeTestResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v (body %q)", err, rec.Body.String())
		}
		return resp
	case <-time.After(5 * time.Second):
		t.Fatal("blocked MCP call did not return after Stop")
		return mcpBridgeTestResponse{}
	}
}

func awaitTurnGateProbeStart(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("blocking tool did not start")
	}
}

func requireMCPTurnDrained(t *testing.T, drained <-chan struct{}) {
	t.Helper()
	select {
	case <-drained:
	default:
		t.Fatal("gate drain channel still open after the blocked call returned")
	}
}

func requireTurnGateRejectsCall(t *testing.T, server *Server, sessionID, token, name string) {
	t.Helper()
	_, resp := serveMCPBridge(t, server, turnGateToolCallRequest(t, 3, sessionID, token, name))
	if resp.Error == nil || resp.Error.Code != -32603 || resp.Error.Message != "MCP callback canceled" {
		t.Fatalf("tools/call while stopped = %+v, want -32603 MCP callback canceled", resp.Error)
	}
}

func requireTurnGateToolListed(t *testing.T, server *Server, sessionID, token, name string) {
	t.Helper()
	code, resp := serveMCPBridge(t, server, newMCPBridgeRequest(t, sessionID, token, mcpBridgeRPC(t, 4, "tools/list", nil)))
	if code != http.StatusOK || resp.Error != nil {
		t.Fatalf("tools/list status=%d error=%+v", code, resp.Error)
	}
	listed, _ := resp.Result["tools"].([]interface{})
	for _, raw := range listed {
		if tool, _ := raw.(map[string]interface{}); tool["name"] == name {
			return
		}
	}
	t.Fatalf("tools/list missing %q: %#v", name, resp.Result)
}

func requireTurnGateEchoAfterResume(t *testing.T, server *Server, sessionID, token string) {
	t.Helper()
	_, resp := serveMCPBridge(t, server, turnGateToolCallRequest(t, 5, sessionID, token, "gate_echo"))
	text, isError := mcpBridgeCallResultText(t, resp)
	if isError || text != "echo" {
		t.Fatalf("tools/call after Resume = (%q, isError=%v), want (echo, false)", text, isError)
	}
}

func TestMCPBridgeTurnGateStopEndsBlockingToolCallLocally(t *testing.T) {
	server := newMCPBridgeTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	started := registerTurnGateBlockingTool(server, "gate_block")
	registerTurnGateEchoTool(server, "gate_echo")
	gate := llm.NewMCPTurnGate()
	token, revoke := mintTurnGateMCPBridgeToken(t, server, llm.WithMCPTurnGate(context.Background(), gate), sess.ID)
	defer revoke()

	done := serveTurnGateBridgeAsync(server, turnGateToolCallRequest(t, 2, sess.ID, token, "gate_block"))
	awaitTurnGateProbeStart(t, started)

	drained := gate.Stop()
	resp := awaitTurnGateBridgeResponse(t, done)
	if _, isError := mcpBridgeCallResultText(t, resp); !isError {
		t.Fatal("blocked tools/call returned success after Stop")
	}
	requireMCPTurnDrained(t, drained)

	requireTurnGateRejectsCall(t, server, sess.ID, token, "gate_echo")
	requireTurnGateToolListed(t, server, sess.ID, token, "gate_echo")

	gate.Resume()
	requireTurnGateEchoAfterResume(t, server, sess.ID, token)
	if _, _, ok := server.mcpBridge.resolve(token); !ok {
		t.Fatal("bridge token was revoked by Stop")
	}
}

func TestMCPBridgeTurnGateStopEndsRelayedToolCall(t *testing.T) {
	parent, child, base, id := newMCPRelayPair(t)
	relay, _, _ := openTestMCPRelay(t, parent, child, base, id)
	started := registerTurnGateBlockingTool(child, "gate_block")
	registerTurnGateEchoTool(child, "gate_echo")
	gate := llm.NewMCPTurnGate()
	ctx := llm.WithMCPTurnGate(context.WithValue(t.Context(), mcpRelayContextKey{}, relay), gate)
	token, revoke := mintTurnGateMCPBridgeToken(t, parent, ctx, relay.id)
	defer revoke()

	done := serveTurnGateBridgeAsync(parent, turnGateToolCallRequest(t, 2, relay.id, token, "gate_block"))
	awaitTurnGateProbeStart(t, started)

	drained := gate.Stop()
	resp := awaitTurnGateBridgeResponse(t, done)
	if resp.Error == nil {
		t.Fatalf("relayed tools/call survived Stop: %+v", resp.Result)
	}
	requireMCPTurnDrained(t, drained)

	requireTurnGateRejectsCall(t, parent, relay.id, token, "gate_echo")
	requireTurnGateToolListed(t, parent, relay.id, token, "gate_echo")

	gate.Resume()
	requireTurnGateEchoAfterResume(t, parent, relay.id, token)
}
