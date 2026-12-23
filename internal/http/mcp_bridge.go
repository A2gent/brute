// mcp_bridge.go implements the session-scoped MCP server that exposes A2gent
// tools (question, tasks, suggest_*, image generation, integrations) to
// Claude Code CLI and Cursor Agent CLI.
// The CLI runs as a subprocess of brute and calls back over loopback HTTP, so
// brute is both the parent (blocked on the subprocess) and the callee; the
// per-invocation bearer token is what binds MCP requests to the owning session.
package http

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/antigravitycli"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
	"github.com/go-chi/chi/v5"
)

const (
	mcpBridgeProtocolVersion = "2024-11-05"
	mcpBridgeMaxBodyBytes    = 4 << 20
	mcpBridgeMinToolMargin   = 10 * time.Second
)

func mcpBridgeToolBudget(timeout time.Duration) time.Duration {
	return timeout - max(timeout/10, mcpBridgeMinToolMargin)
}

// mcpBridgeExcludedTools keeps the CLI on its own native equivalents and
// blocks compound calls and MCP-through-MCP. Delegation is filtered by the
// session tool manager, which prevents delegated children from delegating again.
var mcpBridgeExcludedTools = map[string]struct{}{
	"bash": {}, "code_execution": {}, "read": {}, "write": {}, "edit": {},
	"replace_lines": {}, "insert_lines": {}, "file_search": {}, "content_search": {},
	"glob": {}, "find_files": {}, "grep": {}, "filter": {}, "man": {},
	"parallel": {}, "pipeline": {},
	"mcp_call": {}, "mcp_list_tools": {}, "mcp_manage": {},
}

func mcpBridgeToolExposed(name string) bool {
	// Manager normalizes qualified names, so reject aliases before filtering.
	if strings.Contains(name, ".") {
		return false
	}
	_, excluded := mcpBridgeExcludedTools[name]
	return !excluded
}

// mcpBridgeToken binds one CLI invocation to exactly one session. cancel is
// invoked on revoke so pending blocked calls (a held question) do not leak.
type mcpBridgeToken struct {
	sessionID   string
	ctx         context.Context
	cancel      context.CancelFunc
	relay       *mcpRelay
	toolTimeout time.Duration
}

type mcpBridgeState struct {
	mu     sync.Mutex
	tokens map[string]*mcpBridgeToken
	relays map[string]*mcpRelay
}

func newMCPBridgeState() *mcpBridgeState {
	return &mcpBridgeState{
		tokens: make(map[string]*mcpBridgeToken),
		relays: make(map[string]*mcpRelay),
	}
}

func (st *mcpBridgeState) mint(sessionID string) (string, func(), error) {
	return st.mintWithContext(context.Background(), sessionID)
}

func (st *mcpBridgeState) mintWithContext(parent context.Context, sessionID string) (string, func(), error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", nil, err
	}
	token := hex.EncodeToString(buf)
	ctx, cancel := context.WithCancel(parent)

	st.mu.Lock()
	st.tokens[token] = &mcpBridgeToken{sessionID: sessionID, ctx: ctx, cancel: cancel}
	st.mu.Unlock()

	var once sync.Once
	revoke := func() {
		once.Do(func() {
			cancel()
			st.mu.Lock()
			delete(st.tokens, token)
			st.mu.Unlock()
		})
	}
	return token, revoke, nil
}

func (st *mcpBridgeState) resolve(token string) (string, context.Context, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	entry, ok := st.tokens[token]
	if !ok || entry == nil || entry.ctx.Err() != nil {
		return "", nil, false
	}
	return entry.sessionID, entry.ctx, true
}

// claudecliMCPBridgeHook implements claudecli.MCPBridgeHook: it mints a
// per-invocation token and returns the inline --mcp-config JSON for the CLI.
func (s *Server) claudecliMCPBridgeHook(ctx context.Context, sessionID string) (string, func(), error) {
	if s == nil || s.mcpBridge == nil {
		return "", nil, nil
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", nil, nil
	}
	relay, _ := ctx.Value(mcpRelayContextKey{}).(*mcpRelay)
	if relay != nil {
		if relay.id != sessionID || relay.ctx.Err() != nil {
			return "", nil, fmt.Errorf("invalid MCP relay context")
		}
	} else if _, err := s.sessionManager.Get(sessionID); err != nil {
		return "", nil, nil
	}
	token, revoke, err := s.mcpBridge.mintWithContext(ctx, sessionID)
	if err != nil {
		return "", nil, err
	}
	if relay != nil {
		s.mcpBridge.mu.Lock()
		s.mcpBridge.tokens[token].relay = relay
		s.mcpBridge.mu.Unlock()
	}
	if timeout, ok := llm.MCPToolTimeout(ctx); ok {
		s.mcpBridge.mu.Lock()
		s.mcpBridge.tokens[token].toolTimeout = timeout
		s.mcpBridge.mu.Unlock()
	}
	cfg := map[string]interface{}{
		"mcpServers": map[string]interface{}{
			"a2gent": map[string]interface{}{
				"type": "http",
				"url":  fmt.Sprintf("http://127.0.0.1:%d/mcp/sessions/%s", s.Port(), sessionID),
				"headers": map[string]string{
					"Authorization": "Bearer " + token,
				},
			},
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		revoke()
		return "", nil, err
	}
	return string(data), revoke, nil
}

type mcpBridgeRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpBridgeRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpBridgeRPCResponse struct {
	JSONRPC string             `json:"jsonrpc"`
	ID      json.RawMessage    `json:"id"`
	Result  interface{}        `json:"result,omitempty"`
	Error   *mcpBridgeRPCError `json:"error,omitempty"`
}

func (m *mcpBridgeRPCMessage) isNotification() bool {
	return len(m.ID) == 0 || string(m.ID) == "null"
}

const mcpBridgeCallbackCanceledMessage = "MCP callback canceled"

func enterMCPBridgeTurnCall(ctx context.Context, msg *mcpBridgeRPCMessage) (context.Context, func(), error) {
	gate := llm.MCPTurnGateFrom(ctx)
	if gate == nil || strings.TrimSpace(msg.Method) != "tools/call" {
		return ctx, func() {}, nil
	}
	return gate.Enter(ctx)
}

func (s *Server) handleMCPBridge(w http.ResponseWriter, r *http.Request) {
	if s.mcpBridge == nil {
		s.errorResponse(w, http.StatusServiceUnavailable, "MCP bridge is unavailable")
		return
	}
	// WHY: brute binds 0.0.0.0 without authentication, and this endpoint can
	// execute the session's full tool surface; loopback-only keeps it local.
	sessionID := chi.URLParam(r, "sessionID")
	token := mcpBridgeBearerToken(r)
	boundSessionID, tokenCtx, ok := s.mcpBridge.resolve(token)
	// Docker children call from the Docker network on Linux; only their
	// path-free parent-tools capability is accepted from outside loopback.
	docker := false
	if ok {
		docker, _ = tokenCtx.Value(parentAgentToolsDockerKey{}).(bool)
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) && !docker {
		s.errorResponse(w, http.StatusForbidden, "MCP bridge is only reachable from loopback")
		return
	}
	if !ok {
		s.errorResponse(w, http.StatusUnauthorized, "invalid or revoked MCP bridge token")
		return
	}
	if boundSessionID != sessionID {
		s.errorResponse(w, http.StatusForbidden, "MCP bridge token does not match session")
		return
	}
	s.mcpBridge.mu.Lock()
	relay := s.mcpBridge.tokens[token]
	var remote *mcpRelay
	var toolTimeout time.Duration
	if relay != nil {
		remote = relay.relay
		toolTimeout = relay.toolTimeout
	}
	s.mcpBridge.mu.Unlock()
	if relay == nil {
		s.errorResponse(w, http.StatusUnauthorized, "revoked MCP bridge token")
		return
	}
	callCtx, cancel := context.WithCancel(tokenCtx)
	defer cancel()
	if toolTimeout > 0 {
		callCtx = tools.WithCallDeadline(callCtx, time.Now().Add(mcpBridgeToolBudget(toolTimeout)))
	}
	// A host or Docker child forwards its own CLI bridge call here, so the CLI
	// MCP timeout still applies and delegation must return a job ID.
	if r.Header.Get(delegationAsyncHeader) == "1" {
		callCtx = withDelegationAsync(callCtx)
	}
	stop := context.AfterFunc(r.Context(), cancel)
	defer stop()
	var sess *session.Session
	if remote == nil {
		var err error
		sess, err = s.sessionManager.Get(sessionID)
		if err != nil {
			s.errorResponse(w, http.StatusNotFound, "Session not found: "+err.Error())
			return
		}
	}
	dispatch := func(msg *mcpBridgeRPCMessage) *mcpBridgeRPCResponse {
		if msg.isNotification() {
			return nil
		}
		turnCtx, leave, err := enterMCPBridgeTurnCall(callCtx, msg)
		if err != nil {
			return &mcpBridgeRPCResponse{JSONRPC: "2.0", ID: msg.ID, Error: &mcpBridgeRPCError{Code: -32603, Message: mcpBridgeCallbackCanceledMessage}}
		}
		defer leave()
		if remote != nil {
			return remote.call(turnCtx, msg)
		}
		return s.dispatchMCPBridgeMessage(turnCtx, sess, msg)
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpBridgeMaxBodyBytes))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "failed to read request body: "+err.Error())
		return
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		s.errorResponse(w, http.StatusBadRequest, "empty request body")
		return
	}

	if strings.HasPrefix(trimmed, "[") {
		var batch []mcpBridgeRPCMessage
		if err := json.Unmarshal(body, &batch); err != nil {
			s.writeMCPBridgeRPCError(w, json.RawMessage("null"), -32700, "parse error: "+err.Error())
			return
		}
		responses := make([]mcpBridgeRPCResponse, 0, len(batch))
		for i := range batch {
			if resp := dispatch(&batch[i]); resp != nil {
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		s.jsonResponse(w, http.StatusOK, responses)
		return
	}

	var msg mcpBridgeRPCMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		s.writeMCPBridgeRPCError(w, json.RawMessage("null"), -32700, "parse error: "+err.Error())
		return
	}
	resp := dispatch(&msg)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.jsonResponse(w, http.StatusOK, resp)
}

func (s *Server) dispatchMCPBridgeMessage(tokenCtx context.Context, sess *session.Session, msg *mcpBridgeRPCMessage) *mcpBridgeRPCResponse {
	if msg.isNotification() {
		return nil
	}
	resp := &mcpBridgeRPCResponse{JSONRPC: "2.0", ID: msg.ID}
	if err := tokenCtx.Err(); err != nil {
		resp.Error = &mcpBridgeRPCError{Code: -32603, Message: mcpBridgeCallbackCanceledMessage}
		return resp
	}

	switch strings.TrimSpace(msg.Method) {
	case "initialize":
		protocolVersion := mcpBridgeProtocolVersion
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(msg.Params, &params); err == nil && strings.TrimSpace(params.ProtocolVersion) != "" {
			protocolVersion = strings.TrimSpace(params.ProtocolVersion)
		}
		resp.Result = map[string]interface{}{
			"protocolVersion": protocolVersion,
			"capabilities": map[string]interface{}{
				"tools": map[string]interface{}{"listChanged": false},
			},
			"serverInfo": map[string]interface{}{
				"name":    "a2gent-brute",
				"version": "1.0.0",
			},
		}
	case "ping":
		resp.Result = map[string]interface{}{}
	case "tools/list":
		resp.Result = map[string]interface{}{"tools": s.mcpBridgeToolListContext(tokenCtx, sess)}
	case "tools/call":
		text, isError, result, rpcErr := s.mcpBridgeCallToolResult(tokenCtx, sess, msg.Params)
		if rpcErr != nil {
			resp.Error = rpcErr
			break
		}
		payload := map[string]interface{}{
			"content": []map[string]interface{}{{"type": "text", "text": text}},
			"isError": isError,
		}
		// Only the internal, allow-listed parent capability receives native tool
		// results. Normal MCP clients keep the existing text-only contract.
		if scoped, _ := tokenCtx.Value(parentAgentToolsScopeKey{}).(bool); scoped && result != nil {
			payload["structuredContent"] = map[string]interface{}{"a2gentToolResult": result}
		}
		resp.Result = payload
	default:
		resp.Error = &mcpBridgeRPCError{Code: -32601, Message: "method not found: " + msg.Method}
	}
	return resp
}

func (s *Server) mcpBridgeToolList(sess *session.Session) []map[string]interface{} {
	return s.mcpBridgeToolListContext(context.Background(), sess)
}

func (s *Server) mcpBridgeToolListContext(ctx context.Context, sess *session.Session) []map[string]interface{} {
	manager := s.toolManagerForSession(sess)
	if manager == nil {
		return []map[string]interface{}{}
	}
	defs := manager.GetDefinitions()
	out := make([]map[string]interface{}, 0, len(defs))
	for _, def := range defs {
		name := strings.TrimSpace(def.Name)
		if name == "" || !mcpBridgeToolExposedContext(ctx, name) {
			continue
		}
		description := def.Description
		if manual := manager.Manual(name); manual != "" {
			description += "\n\n" + manual
		}
		out = append(out, map[string]interface{}{
			"name":        name,
			"description": description,
			"inputSchema": def.InputSchema,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["name"].(string) < out[j]["name"].(string)
	})
	return out
}

func (s *Server) mcpBridgeCallTool(tokenCtx context.Context, sess *session.Session, params json.RawMessage) (string, bool, *mcpBridgeRPCError) {
	text, failed, _, rpcErr := s.mcpBridgeCallToolResult(tokenCtx, sess, params)
	return text, failed, rpcErr
}

func (s *Server) mcpBridgeCallToolResult(tokenCtx context.Context, sess *session.Session, params json.RawMessage) (string, bool, *tools.Result, *mcpBridgeRPCError) {
	if err := tokenCtx.Err(); err != nil {
		return err.Error(), true, nil, nil
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		return "", false, nil, &mcpBridgeRPCError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}
	}
	name := strings.TrimSpace(call.Name)
	if name == "" {
		return "", false, nil, &mcpBridgeRPCError{Code: -32602, Message: "tool name is required"}
	}
	if !mcpBridgeToolExposedContext(tokenCtx, name) {
		return fmt.Sprintf("tool %q is not exposed over the MCP bridge", name), true, nil, nil
	}
	if len(call.Arguments) == 0 {
		call.Arguments = json.RawMessage("{}")
	}
	antigravitycli.RecordBridgeCall(sess.ID, name, call.Arguments)

	workDir := s.resolveSessionWorkDir(sess)
	if scoped, _ := tokenCtx.Value(parentAgentToolsScopeKey{}).(bool); scoped {
		if boundDir, ok := tokenCtx.Value(parentAgentToolsWorkDirKey{}).(string); ok {
			workDir = boundDir
		}
	}
	manager := s.toolManagerForSessionWorkDir(sess, workDir)
	if manager == nil {
		return "tool manager unavailable", true, nil, nil
	}
	if _, ok := manager.Get(name); !ok {
		return fmt.Sprintf("tool not found: %s", name), true, nil, nil
	}

	ctx := context.WithValue(tokenCtx, "session_id", sess.ID)
	if scoped, _ := tokenCtx.Value(parentAgentToolsScopeKey{}).(bool); !scoped {
		ctx = withDelegationAsync(ctx)
	}
	if sess.ProjectID != nil && strings.TrimSpace(*sess.ProjectID) != "" {
		ctx = context.WithValue(ctx, "projectID", strings.TrimSpace(*sess.ProjectID))
	}
	ctx = s.withIntegrationScope(ctx, sess)
	ctx = s.withPromptCacheWait(ctx, sess)
	ctx = tools.WithProgressCallback(ctx, func(ev tools.ProgressEvent) {
		toolCallID, turnID := strings.TrimSpace(ev.ToolCallID), ""
		if toolCallID == "" {
			toolCallID, turnID = s.resolveLiveRuntimeToolCall(sess.ID, name, call.Arguments)
		}
		s.publishSessionEvent(sess.ID, ChatStreamEvent{
			Type:   "tool_progress",
			TurnID: turnID,
			ToolProgress: &StreamToolProgressEvent{
				ToolCallID: toolCallID,
				ToolName:   ev.ToolName,
				Status:     ev.Status,
				Content:    ev.Content,
				Metadata:   ev.Metadata,
			},
		})
	})

	if err := ctx.Err(); err != nil {
		return err.Error(), true, nil, nil
	}
	result, err := manager.Execute(ctx, name, call.Arguments)
	if err != nil {
		return fmt.Sprintf("Error: %v", err), true, nil, nil
	}
	if result == nil {
		return "tool returned no result", true, result, nil
	}
	if !result.Success {
		message := strings.TrimSpace(result.Error)
		if message == "" {
			message = strings.TrimSpace(result.Output)
		}
		if message == "" {
			message = "tool returned unsuccessful result"
		}
		// Preserve child identity in the text payload too: CLI tool_result events
		// do not retain arbitrary MCP metadata on failures.
		if len(result.Metadata) > 0 && isDelegationTool(name) {
			payload := make(map[string]interface{}, len(result.Metadata)+2)
			for key, value := range result.Metadata {
				payload[key] = value
			}
			payload["success"] = false
			payload["error"] = message
			if encoded, err := json.Marshal(payload); err == nil {
				return string(encoded), true, result, nil
			}
		}
		return "Error: " + message, true, result, nil
	}
	if name == "question" {
		return mcpBridgeQuestionParked, false, result, nil
	}
	return result.Output, false, result, nil
}

// mcpBridgeQuestionParked is returned once the question tool has persisted the
// question (pending_question + input_required). WHY: holding tools/call open
// until the user answers kept the CLI alive and timed out; instead the turn ends
// and POST /sessions/{id}/answer resumes the same CLI session with the answer.
const mcpBridgeQuestionParked = "Question delivered to the user. Reply with one short sentence saying you are waiting for their answer, then end your turn now without further tool calls. The answer will arrive as the next user message."

func (s *Server) writeMCPBridgeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	s.jsonResponse(w, http.StatusOK, mcpBridgeRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &mcpBridgeRPCError{Code: code, Message: message},
	})
}

func mcpBridgeBearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) > len("Bearer ") && strings.EqualFold(header[:len("Bearer ")], "Bearer ") {
		return strings.TrimSpace(header[len("Bearer "):])
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
