package http

import (
	"bytes"
	"context"
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func putAgentDevices(t *testing.T, server *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	server.handlePutAgentDevices(rec, httptest.NewRequest(stdhttp.MethodPut, "/agent-devices", bytes.NewBufferString(body)))
	return rec
}

func TestAgentDevicesPutValidatesAndRoundTrips(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	if rec := putAgentDevices(t, server, `{"devices":[{"name":"bad","url":"ftp://x"}]}`); rec.Code != stdhttp.StatusBadRequest {
		t.Fatalf("invalid URL status = %d", rec.Code)
	}
	rec := putAgentDevices(t, server, `{"devices":[{"id":"a","name":" Mini ","url":"http://10.0.0.2:5445/","ssh_user":" artjom "},{"name":"","url":"http://10.0.0.2:5445"},{"name":"Self","url":"http://127.0.0.1:5445","ssh_user":"bad;user","current":true}]}`)
	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}

	got := server.agentDevices()
	if len(got) != 2 || got[0].Name != "Mini" || got[0].URL != "http://10.0.0.2:5445" || got[0].SSHUser != "artjom" || got[1].SSHUser != "" || !got[1].Current {
		t.Fatalf("devices = %+v", got)
	}
	remote := server.remoteAgentDevices()
	if len(remote) != 1 || remote[0].Name != "Mini" {
		t.Fatalf("remote devices = %+v", remote)
	}
	if _, err := server.findRemoteAgentDevice("self"); err == nil {
		t.Fatal("current device must not be a remote delegation target")
	}
	if device, err := server.findRemoteAgentDevice("mini"); err != nil || device.URL != "http://10.0.0.2:5445" {
		t.Fatalf("find by name = %+v, %v", device, err)
	}
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := server.store.GetSettings()
	snapshot := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("delegate_to_agent", "list_agents"), false))
	if strings.Contains(snapshot.CombinedPrompt, "http://10.0.0.2:5445") || strings.Contains(snapshot.CombinedPrompt, "Other devices of the user") {
		t.Fatalf("agent devices must not be embedded in system prompt:\n%s", snapshot.CombinedPrompt)
	}
}

func TestListAgentsIncludesRemoteDeviceAgents(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path != "/unified-agents/" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"agents":[{"id":"designer","name":"Designer","definition":{"agent":{"description":"UI work"}}},{"id":"coder","name":"Coder"}]}`))
	}))
	defer remote.Close()
	offline := httptest.NewServer(stdhttp.NotFoundHandler())
	offline.Close()

	body, _ := json.Marshal(map[string]interface{}{"devices": []agentDevice{{Name: "Studio", URL: remote.URL}, {Name: "Laptop", URL: offline.URL}}})
	if rec := putAgentDevices(t, server, string(body)); rec.Code != stdhttp.StatusOK {
		t.Fatalf("put status = %d", rec.Code)
	}

	result, err := (&listAgentsTool{server: server}).Execute(context.Background(), json.RawMessage(`{"query":"ui"}`))
	if err != nil || !result.Success {
		t.Fatalf("list_agents failed: %v %+v", err, result)
	}
	var out struct {
		Devices []remoteDeviceListing `json:"devices"`
	}
	if err := json.Unmarshal([]byte(result.Output), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Devices) != 2 {
		t.Fatalf("devices = %+v", out.Devices)
	}
	studio, laptop := out.Devices[0], out.Devices[1]
	if !studio.Online || len(studio.Agents) != 1 || studio.Agents[0].ID != "designer" || studio.Agents[0].Description != "UI work" {
		t.Fatalf("studio = %+v", studio)
	}
	if laptop.Online || laptop.Error == "" {
		t.Fatalf("offline device = %+v", laptop)
	}
}

func TestDelegateToAgentRunsOnRemoteDevice(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	var created CreateSessionRequest
	remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(stdhttp.StatusOK)
		case "/sessions":
			_ = json.NewDecoder(r.Body).Decode(&created)
			w.WriteHeader(stdhttp.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"remote-child","agent_id":"build","status":"idle","created_at":"2026-01-01T00:00:00Z"}`))
		case "/sessions/remote-child/chat/stream":
			var chat ChatRequest
			_ = json.NewDecoder(r.Body).Decode(&chat)
			w.Header().Set("Content-Type", "application/x-ndjson")
			_ = json.NewEncoder(w).Encode(map[string]string{"type": "done", "content": "done: " + chat.Message, "status": "completed"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer remote.Close()
	body, _ := json.Marshal(map[string]interface{}{"devices": []agentDevice{{Name: "Studio", URL: remote.URL}}})
	if rec := putAgentDevices(t, server, string(body)); rec.Code != stdhttp.StatusOK {
		t.Fatalf("put status = %d", rec.Code)
	}

	tool := newDelegateToAgentTool(server)
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"designer","device":"Studio","task":"draw"}`))
	if err != nil || !result.Success {
		t.Fatalf("delegation failed: %v %+v", err, result)
	}
	if created.UnifiedAgentID != "designer" || created.Metadata["source"] != "delegate_to_agent" {
		t.Fatalf("create payload = %+v", created)
	}
	if !strings.Contains(result.Output, "done: draw") || !strings.Contains(result.Output, "remote-child") {
		t.Fatalf("output = %s", result.Output)
	}

	created = CreateSessionRequest{}
	if result, _ := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"main","device":"Studio","task":"hi"}`)); !result.Success || created.UnifiedAgentID != "" {
		t.Fatalf("main agent delegation: %+v payload=%+v", result, created)
	}

	if result, _ := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"designer","device":"Nope","task":"x"}`)); result.Success || !strings.Contains(result.Error, "Studio") {
		t.Fatalf("unknown device result = %+v", result)
	}
}
