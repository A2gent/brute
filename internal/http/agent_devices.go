package http

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	nethttp "net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/tools"
)

// WHY: Caesar owns the device list (it stores it per browser); it mirrors the list into
// the Brute it talks to so sessions here can reach agents on the user's other machines.
const agentDevicesSettingKey = "A2GENT_AGENT_DEVICES_JSON"

const agentDeviceProbeTimeout = 4 * time.Second

type agentDevice struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Current bool   `json:"current,omitempty"`
}

type remoteDeviceAgent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type remoteDeviceListing struct {
	Name   string              `json:"name"`
	URL    string              `json:"url"`
	Online bool                `json:"online"`
	Error  string              `json:"error,omitempty"`
	Agents []remoteDeviceAgent `json:"agents,omitempty"`
}

func normalizeAgentDeviceURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid device URL %q", raw)
	}
	return trimmed, nil
}

func sanitizeAgentDevices(input []agentDevice) ([]agentDevice, error) {
	out := make([]agentDevice, 0, len(input))
	seen := map[string]struct{}{}
	for _, device := range input {
		normalized, err := normalizeAgentDeviceURL(device.URL)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[normalized]; dup {
			continue
		}
		seen[normalized] = struct{}{}
		name := strings.TrimSpace(device.Name)
		if name == "" {
			name = normalized
		}
		out = append(out, agentDevice{ID: strings.TrimSpace(device.ID), Name: name, URL: normalized, Current: device.Current})
	}
	return out, nil
}

func (s *Server) agentDevices() []agentDevice {
	settings, err := s.store.GetSettings()
	if err != nil {
		return nil
	}
	raw := strings.TrimSpace(settings[agentDevicesSettingKey])
	if raw == "" {
		return nil
	}
	var devices []agentDevice
	if err := json.Unmarshal([]byte(raw), &devices); err != nil {
		logging.Warn("Invalid %s: %v", agentDevicesSettingKey, err)
		return nil
	}
	devices, err = sanitizeAgentDevices(devices)
	if err != nil {
		return nil
	}
	return devices
}

func (s *Server) remoteAgentDevices() []agentDevice {
	all := s.agentDevices()
	out := make([]agentDevice, 0, len(all))
	for _, device := range all {
		if !device.Current {
			out = append(out, device)
		}
	}
	return out
}

func (s *Server) findRemoteAgentDevice(ref string) (*agentDevice, error) {
	ref = strings.TrimSpace(ref)
	devices := s.remoteAgentDevices()
	normalizedRef, _ := normalizeAgentDeviceURL(ref)
	for i := range devices {
		if devices[i].ID == ref || devices[i].URL == normalizedRef || strings.EqualFold(devices[i].Name, ref) {
			return &devices[i], nil
		}
	}
	names := make([]string, 0, len(devices))
	for _, device := range devices {
		names = append(names, device.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("device %q not found: no other devices are configured (add them in Caesar Settings -> Devices)", ref)
	}
	return nil, fmt.Errorf("device %q not found; known devices: %s", ref, strings.Join(names, ", "))
}

func (s *Server) handleGetAgentDevices(w nethttp.ResponseWriter, r *nethttp.Request) {
	devices := s.agentDevices()
	if devices == nil {
		devices = []agentDevice{}
	}
	s.jsonResponse(w, nethttp.StatusOK, map[string]interface{}{"devices": devices})
}

func (s *Server) handlePutAgentDevices(w nethttp.ResponseWriter, r *nethttp.Request) {
	var req struct {
		Devices []agentDevice `json:"devices"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}
	devices, err := sanitizeAgentDevices(req.Devices)
	if err != nil {
		s.errorResponse(w, nethttp.StatusBadRequest, err.Error())
		return
	}
	data, err := json.Marshal(devices)
	if err != nil {
		s.errorResponse(w, nethttp.StatusInternalServerError, err.Error())
		return
	}
	if err := s.saveSingleSetting(agentDevicesSettingKey, string(data)); err != nil {
		s.errorResponse(w, nethttp.StatusInternalServerError, "Failed to save devices: "+err.Error())
		return
	}
	s.jsonResponse(w, nethttp.StatusOK, map[string]interface{}{"devices": devices})
}

func fetchRemoteDeviceAgents(ctx context.Context, baseURL string) ([]remoteDeviceAgent, error) {
	ctx, cancel := context.WithTimeout(ctx, agentDeviceProbeTimeout)
	defer cancel()
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, baseURL+"/unified-agents/", nil)
	if err != nil {
		return nil, err
	}
	client := &nethttp.Client{CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var body struct {
		Agents []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			Runtime    string `json:"runtime"`
			Definition *struct {
				Agent struct {
					Description string `json:"description"`
				} `json:"agent"`
			} `json:"definition"`
		} `json:"agents"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("invalid agents response: %w", err)
	}
	agents := make([]remoteDeviceAgent, 0, len(body.Agents))
	for _, item := range body.Agents {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		agent := remoteDeviceAgent{ID: item.ID, Name: firstNonEmptyLocalAgentString(strings.TrimSpace(item.Name), item.ID)}
		if item.Definition != nil {
			agent.Description = strings.TrimSpace(item.Definition.Agent.Description)
		}
		agents = append(agents, agent)
	}
	return agents, nil
}

func listRemoteDeviceAgents(ctx context.Context, devices []agentDevice) []remoteDeviceListing {
	out := make([]remoteDeviceListing, len(devices))
	var wg sync.WaitGroup
	for i, device := range devices {
		wg.Add(1)
		go func(i int, device agentDevice) {
			defer wg.Done()
			listing := remoteDeviceListing{Name: device.Name, URL: device.URL}
			agents, err := fetchRemoteDeviceAgents(ctx, device.URL)
			if err != nil {
				listing.Error = err.Error()
			} else {
				listing.Online = true
				listing.Agents = agents
			}
			out[i] = listing
		}(i, device)
	}
	wg.Wait()
	return out
}

func (s *Server) resolveAgentDevicesSection() (string, int) {
	devices := s.remoteAgentDevices()
	if len(devices) == 0 {
		return "", 0
	}
	lines := []string{"Other devices of the user (list_agents shows their agents; delegate with delegate_to_agent and device=<name>, agent_id=main for the device's main agent):"}
	for _, device := range devices {
		lines = append(lines, fmt.Sprintf("- %s - %s", device.Name, device.URL))
	}
	section := strings.Join(lines, "\n")
	return section, estimateTokensApprox(section)
}

const remoteDeviceMainAgentID = "main"

func (s *Server) runRemoteDeviceDelegation(ctx context.Context, device *agentDevice, agentID, task string) (*tools.Result, error) {
	fail := func(msg string, extra map[string]interface{}) *tools.Result {
		metadata := map[string]interface{}{"device": device.Name, "agent_api_url": device.URL, "agent_id": agentID, "agent_runtime": "remote_device"}
		for k, v := range extra {
			metadata[k] = v
		}
		return &tools.Result{Success: false, Error: msg, Metadata: metadata}
	}
	taskCtx, cancel := context.WithTimeout(ctx, dockerDelegationTaskTimeout())
	defer cancel()
	client := &nethttp.Client{CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }}

	healthCtx, healthCancel := context.WithTimeout(taskCtx, agentDeviceProbeTimeout)
	err := waitForLocalDockerAgentHTTP(healthCtx, client, device.URL)
	healthCancel()
	if err != nil {
		return fail(fmt.Sprintf("device %q is offline: %s", device.Name, err.Error()), nil), nil
	}

	parentSessionID, _ := ctx.Value("session_id").(string)
	createPayload := CreateSessionRequest{
		AgentID:  "build",
		Metadata: map[string]interface{}{"source": "delegate_to_agent", "parent_session_id": parentSessionID},
	}
	if agentID != remoteDeviceMainAgentID {
		createPayload.UnifiedAgentID = agentID
	}
	var created CreateSessionResponse
	if err := postLocalDockerAgentJSON(taskCtx, client, device.URL+"/sessions", createPayload, &created); err != nil {
		return fail(fmt.Sprintf("failed to create session on device %q: %s", device.Name, err.Error()), nil), nil
	}
	defer func() {
		if taskCtx.Err() != nil {
			cancelDockerDelegationChild(device.URL, created.ID)
		}
	}()
	logging.Info("Remote device delegation started: parent=%s device=%s agent=%s child=%s", parentSessionID, device.Name, agentID, created.ID)

	chatResp, err := postLocalDockerAgentChatStream(taskCtx, client, device.URL+"/sessions/"+created.ID+"/chat/stream", ChatRequest{Message: task}, nil)
	childMeta := map[string]interface{}{"child_session_id": created.ID, "parent_session_id": parentSessionID}
	if err != nil {
		return fail(fmt.Sprintf("agent %q on device %q failed (child session %s): %s", agentID, device.Name, created.ID, err.Error()), childMeta), nil
	}
	responseText := strings.TrimSpace(chatResp.Content)
	if responseText == "" {
		return fail(emptyDockerDelegationMessage(agentID, created.ID, chatResp), childMeta), nil
	}
	payload := map[string]interface{}{
		"success":           true,
		"agent_runtime":     "remote_device",
		"agent_id":          agentID,
		"device":            device.Name,
		"agent_api_url":     device.URL,
		"child_session_id":  created.ID,
		"parent_session_id": parentSessionID,
		"response":          responseText,
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, err
	}
	metadata := map[string]interface{}{"agent_runtime": "remote_device", "agent_name": agentID, "device": device.Name, "agent_api_url": device.URL, "child_session_id": created.ID, "parent_session_id": parentSessionID}
	return &tools.Result{Success: true, Output: string(body), Metadata: metadata}, nil
}
