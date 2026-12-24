// agent_dispatch_tool.go implements the unified delegate_to_agent tool. Local
// configured agents start on demand as host processes or Docker containers;
// remote agents stay on the A2A flow.
package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

const (
	dockerDelegationStartTimeout       = 30 * time.Second
	defaultDockerDelegationTaskTimeout = 12 * time.Hour
	dockerDelegationTaskTimeoutEnvVar  = "A2GENT_DOCKER_DELEGATION_TIMEOUT"
	dockerDelegationStreamBodyLimit    = 1024 * 1024
)

type delegateToAgentTool struct {
	server *Server
}

type delegateToAgentParams struct {
	AgentID string `json:"agent_id"`
	Task    string `json:"task"`
	Device  string `json:"device,omitempty"`
}

func newDelegateToAgentTool(server *Server) *delegateToAgentTool {
	return &delegateToAgentTool{server: server}
}

func dockerDelegationTaskTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv(dockerDelegationTaskTimeoutEnvVar))
	if raw == "" {
		return defaultDockerDelegationTaskTimeout
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		logging.Warn("Invalid %s=%q, using default %s", dockerDelegationTaskTimeoutEnvVar, raw, defaultDockerDelegationTaskTimeout)
		return defaultDockerDelegationTaskTimeout
	}
	return parsed
}

func (t *delegateToAgentTool) Name() string {
	return "delegate_to_agent"
}

func (t *delegateToAgentTool) Description() string {
	return "Delegate a well-scoped task to a configured agent (local host/Docker agents start on demand; remote agents run via A2A) to offload work and save context. Returns the response and child session ID; if status is `running` with a job_id, call wait_for_agent with it."
}

func (t *delegateToAgentTool) Manual() string {
	return `Local configured agents start automatically on demand as host processes or isolated Docker containers, according to their runtime configuration, and are reused while running. Remote agents run through external A2A. The dispatcher resolves the agent by ID and routes the task to the right runtime.

Use this to offload well-scoped tasks and reduce context usage in your main session. Returns the agent's response and the child session ID. When the result has status "running" and a job_id, the agent works in the background: call wait_for_agent with that job_id until it returns the response.`
}

func (t *delegateToAgentTool) Schema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"agent_id": map[string]interface{}{
				"type":        "string",
				"description": "ID of the agent to delegate to: a configured agent ID, or a local Docker agent container name/ID. Use list_agents to find configured agent IDs, or the list in your system prompt.",
			},
			"task": map[string]interface{}{
				"type":        "string",
				"description": "Self-contained task with relevant context, file paths and expected output. The child does not inherit the parent conversation.",
			},
			"device": map[string]interface{}{
				"type":        "string",
				"description": "Optional name or URL of another user device (see list_agents) to run the agent there. Use agent_id=main for that device's main agent.",
			},
		},
		"required": []string{"agent_id", "task"},
	}
}

func (t *delegateToAgentTool) Execute(ctx context.Context, params json.RawMessage) (*tools.Result, error) {
	if denied := t.server.delegationDenied(ctx); denied != nil {
		return denied, nil
	}
	var p delegateToAgentParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid parameters: %w", err)
	}

	agentID := strings.TrimSpace(p.AgentID)
	task := strings.TrimSpace(p.Task)
	if agentID == "" {
		return &tools.Result{Success: false, Error: "agent_id is required"}, nil
	}
	if task == "" {
		return &tools.Result{Success: false, Error: "task is required"}, nil
	}
	run := func(runCtx context.Context) (*tools.Result, error) { return t.dispatch(runCtx, agentID, task) }
	if deviceRef := strings.TrimSpace(p.Device); deviceRef != "" {
		device, err := t.server.findRemoteAgentDevice(deviceRef)
		if err != nil {
			return &tools.Result{Success: false, Error: err.Error()}, nil
		}
		run = func(runCtx context.Context) (*tools.Result, error) {
			return t.server.runRemoteDeviceDelegation(runCtx, device, agentID, task)
		}
	}
	if delegationAsync(ctx) {
		return t.server.startDelegationJob(ctx, agentID, run)
	}
	return run(ctx)
}

func (t *delegateToAgentTool) dispatch(ctx context.Context, agentID, task string) (*tools.Result, error) {
	// Legacy sub-agent rows, stored definitions, and project-folder discoveries
	// all resolve through definitionForUnifiedAgent before local delegation.
	currentProjectID := delegationParentProjectID(ctx, t.server)
	if def, discoveredProjectID, err := t.server.definitionForUnifiedAgent(agentID, currentProjectID); err == nil {
		// WHY: listing and dispatch must share the same project scope so a session
		// cannot call a configured agent that belongs to another project.
		if !agentVisibleInProjectSession(discoveredProjectID, currentProjectID) {
			return &tools.Result{
				Success: false,
				Error:   fmt.Sprintf("agent %q belongs to another project and is not available in this session", agentID),
			}, nil
		}
		return t.server.runDockerDefinitionDelegation(ctx, agentID, def, task)
	}

	// Remote runtime: favorited A2A registry agents, matched by ID or name.
	if favorite := t.server.findFavoriteExternalAgent(agentID); favorite != nil {
		externalParams, err := json.Marshal(delegateToExternalAgentParams{
			TargetAgentID:   favorite.ID,
			TargetAgentName: favorite.Name,
			Task:            task,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to encode external delegation parameters: %w", err)
		}
		return newDelegateToExternalAgentTool(t.server).Execute(ctx, externalParams)
	}

	// Docker runtime: local Brute containers addressed by name or container ID.
	if dockerAgent, err := findLocalBruteContainer(ctx, agentID); err == nil {
		if err := t.server.authorizeDockerDelegationTarget(dockerAgent, currentProjectID); err != nil {
			return &tools.Result{Success: false, Error: err.Error()}, nil
		}
		return t.server.runDockerAgentDelegation(ctx, dockerAgent, task)
	}

	return &tools.Result{
		Success: false,
		Error:   fmt.Sprintf("agent %q not found among configured agents, favorite external agents, or local Docker agents", agentID),
	}, nil
}

// findFavoriteExternalAgent matches a favorited A2A registry agent by ID or
// (case-insensitive) name so remote agents resolve through the same dispatcher.
func (s *Server) findFavoriteExternalAgent(agentID string) *favoriteA2AAgent {
	settings, err := s.store.GetSettings()
	if err != nil {
		return nil
	}
	favorites := parseFavoriteA2AAgents(settings[a2aFavoriteAgentsSettingKey])
	for i := range favorites {
		if favorites[i].ID == agentID || strings.EqualFold(strings.TrimSpace(favorites[i].Name), agentID) {
			return &favorites[i]
		}
	}
	return nil
}

// runStoredDefinitionDelegation routes a delegation to a stored unified agent
// definition. Docker definitions get a warm managed container with the
// workspace policy resolved against the parent session's project.
func (s *Server) runStoredDefinitionDelegation(ctx context.Context, record *storage.AgentDefinitionRecord, task string) (*tools.Result, error) {
	def, err := agentdef.ParseYAML([]byte(record.DefinitionYAML))
	if err != nil {
		return &tools.Result{Success: false, Error: fmt.Sprintf("stored agent definition %q is invalid: %s", record.ID, err.Error())}, nil
	}
	return s.runDockerDefinitionDelegation(ctx, record.ID, def, task)
}

func (s *Server) runSubAgentDockerDelegation(ctx context.Context, sa *storage.SubAgent, task string) (*tools.Result, error) {
	currentProjectID := delegationParentProjectID(ctx, s)
	if !agentVisibleInProjectSession(subAgentProjectID(sa), currentProjectID) {
		return &tools.Result{
			Success: false,
			Error:   fmt.Sprintf("agent %q belongs to another project and is not available in this session", strings.TrimSpace(sa.ID)),
		}, nil
	}
	def, err := agentdef.FromSubAgent(sa)
	if err != nil {
		return &tools.Result{Success: false, Error: "failed to build docker agent definition from saved agent: " + err.Error()}, nil
	}
	return s.runDockerDefinitionDelegation(ctx, sa.ID, def, task)
}

func delegationParentProjectID(ctx context.Context, s *Server) string {
	if parentSessionID, _ := ctx.Value("session_id").(string); parentSessionID != "" {
		if parentSess, sessErr := s.sessionManager.Get(parentSessionID); sessErr == nil && parentSess.ProjectID != nil {
			return strings.TrimSpace(*parentSess.ProjectID)
		}
	}
	return ""
}

func (s *Server) runDockerDefinitionDelegation(ctx context.Context, agentID string, def *agentdef.Definition, task string) (*tools.Result, error) {
	if def.Runtime.Type != agentdef.RuntimeDocker && def.Runtime.Type != agentdef.RuntimeHost {
		return &tools.Result{Success: false, Error: fmt.Sprintf("agent %q has runtime %q; local configured agents must use docker or host runtime", agentID, def.Runtime.Type)}, nil
	}
	currentProjectID := delegationParentProjectID(ctx, s)

	workspace, err := s.resolveDockerWorkspaceBinding(def, currentProjectID)
	if err != nil {
		return &tools.Result{
			Success: false,
			Error:   "failed to prepare docker agent: " + err.Error(),
			Metadata: map[string]interface{}{
				"agent_id":      agentID,
				"agent_runtime": def.Runtime.Type,
			},
		}, nil
	}
	agent, err := s.dockerRuntime.ensureAgentContainerForWorkspace(ctx, def, workspace)
	if err != nil {
		return &tools.Result{
			Success: false,
			Error:   "failed to prepare docker agent: " + err.Error(),
			Metadata: map[string]interface{}{
				"agent_id":      agentID,
				"agent_runtime": def.Runtime.Type,
			},
		}, nil
	}
	workspace.ProjectIntegrationsOnly = def.Tools.ProjectIntegrationsOnly
	return s.runDockerAgentDelegationWithWorkspace(ctx, agent, s.rewriteDockerDelegationTask(task, workspace), &workspace)
}

// runDockerAgentDelegation forwards a task to a local Docker Brute agent. The
// container is reused warm: a stopped container is started and health-checked,
// but `docker run` never happens per delegation.
func (s *Server) runDockerAgentDelegation(ctx context.Context, agent *LocalDockerAgent, task string) (*tools.Result, error) {
	return s.runDockerAgentDelegationWithWorkspace(ctx, agent, task, nil)
}

func (s *Server) runDockerAgentDelegationWithWorkspace(ctx context.Context, agent *LocalDockerAgent, task string, workspace *dockerWorkspaceBinding) (*tools.Result, error) {
	runtimeName := agentRuntimeName(agent)
	daErrorResult := func(errMsg string, extra ...map[string]interface{}) *tools.Result {
		metadata := map[string]interface{}{
			"agent_name":    agent.Name,
			"agent_id":      agent.ID,
			"agent_runtime": runtimeName,
		}
		if workspace != nil {
			metadata["docker_workspace"] = dockerWorkspaceMetadata(*workspace)
		}
		for _, items := range extra {
			for key, value := range items {
				metadata[key] = value
			}
		}
		return &tools.Result{
			Success:  false,
			Error:    errMsg,
			Metadata: metadata,
		}
	}

	if !agent.Running {
		startCtx, cancel := context.WithTimeout(ctx, dockerDelegationStartTimeout)
		_, err := runCommand(startCtx, "docker", "start", agent.ID)
		cancel()
		if err != nil {
			return daErrorResult("failed to start docker agent container: " + err.Error()), nil
		}
		refreshed, err := findLocalBruteContainer(ctx, agent.ID)
		if err != nil {
			return daErrorResult("docker agent started but could not be inspected: " + err.Error()), nil
		}
		agent = refreshed
	}
	if agent.HostPort == 0 || strings.TrimSpace(agent.APIURL) == "" {
		return daErrorResult("docker agent does not expose port 8080 on the host; recreate it with a published port"), nil
	}

	parentSessionID, _ := ctx.Value("session_id").(string)

	taskTimeout := dockerDelegationTaskTimeout()
	taskCtx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	client := &nethttp.Client{}

	healthCtx, healthCancel := context.WithTimeout(taskCtx, dockerDelegationStartTimeout)
	err := waitForLocalDockerAgentHTTP(healthCtx, client, agent.APIURL)
	healthCancel()
	if err != nil {
		return daErrorResult(runtimeName + " agent is not healthy: " + err.Error()), nil
	}

	baseURL := strings.TrimRight(agent.APIURL, "/")
	createMetadata := map[string]interface{}{
		"source":            "delegate_to_agent",
		"parent_session_id": parentSessionID,
	}
	if parent, parentErr := s.sessionManager.Get(parentSessionID); parentErr == nil && sessionSkipsTelegramSync(parent) {
		createMetadata[sessionSkipTelegramSyncKey] = true
	}
	if workspace != nil {
		createMetadata["docker_workspace"] = dockerWorkspaceMetadata(*workspace)
	}
	createPayload := CreateSessionRequest{
		AgentID:  "build",
		Metadata: createMetadata,
	}
	if provider, model := dockerDelegationLLMMetadata(agent); provider != "" {
		createPayload.Provider = provider
		createPayload.Model = model
	}
	var created CreateSessionResponse
	if err := postLocalDockerAgentJSON(taskCtx, client, baseURL+"/sessions", createPayload, &created); err != nil {
		return daErrorResult("failed to create session on " + runtimeName + " agent: " + err.Error()), nil
	}

	// Child runs outlive HTTP disconnects. Cancel the session, not the shared
	// warm container, when the caller stops waiting due to cancellation.
	defer func() {
		if taskCtx.Err() != nil {
			cancelDockerDelegationChild(baseURL, created.ID)
		}
	}()
	s.applyActivityResult(s.activity().registerChild(created.ID, parentSessionID))
	defer func() {
		s.applyActivityResult(s.activity().drop(created.ID))
	}()

	logging.Info("Docker agent delegation started: parent=%s container=%s child=%s task=%s",
		parentSessionID, agent.Name, created.ID, truncateForLog(task, 100))
	s.recordDockerDelegationChildSession(parentSessionID, agent, created.ID, workspace)
	s.reportDockerDelegationToolProgress(ctx, agent, created.ID, workspace, "child_session_created", "Sub-agent session created. Waiting for output stream.", map[string]interface{}{
		"agent_api_url": agent.APIURL,
	})

	headers, revoke, err := s.delegatedAgentToolsHeaders(taskCtx, parentSessionID, runtimeName, workspace)
	if err != nil {
		// Run without parent integrations rather than failing the whole task.
		logging.Warn("Delegation: parent agent tools unavailable for %s: %v", created.ID, err)
		headers, revoke = nil, func() {}
	}
	defer revoke()
	// A redirect must not forward the per-turn parent capability elsewhere.
	client.CheckRedirect = func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }
	var chatResp ChatResponse
	chatResp, err = postLocalDockerAgentChatStreamWithHeaders(taskCtx, client, baseURL+"/sessions/"+created.ID+"/chat/stream", ChatRequest{Message: task}, headers, func(event ChatStreamEvent) {
		s.dockerRuntime.touch(agent.Name)
		s.logDockerDelegationStreamEvent(agent.Name, created.ID, event)
		s.feedSessionActivity(created.ID, event)
		s.reportDockerDelegationStreamProgress(ctx, agent, created.ID, workspace, event)
	})
	if err != nil {
		return daErrorResult(fmt.Sprintf("%s agent '%s' failed (child session %s): %s", runtimeName, agent.Name, created.ID, err.Error()), map[string]interface{}{
			"child_session_id":  created.ID,
			"parent_session_id": parentSessionID,
			"agent_api_url":     agent.APIURL,
			"logs_command":      agentLogsCommand(agent),
		}), nil
	}
	// Refresh idleness after the task so the reaper measures from completion.
	s.dockerRuntime.touch(agent.Name)

	responseText := strings.TrimSpace(chatResp.Content)
	if responseText == "" {
		return daErrorResult(emptyDockerDelegationMessage(agent.Name, created.ID, chatResp), map[string]interface{}{
			"child_session_id":  created.ID,
			"parent_session_id": parentSessionID,
			"agent_api_url":     agent.APIURL,
		}), nil
	}

	payload := map[string]interface{}{
		"success":           true,
		"agent_runtime":     runtimeName,
		"agent_name":        agent.Name,
		"child_session_id":  created.ID,
		"parent_session_id": parentSessionID,
		"agent_api_url":     agent.APIURL,
		"response":          responseText,
	}
	if workspace != nil {
		payload["docker_workspace"] = dockerWorkspaceMetadata(*workspace)
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to encode tool output: %w", err)
	}
	metadata := map[string]interface{}{
		"agent_runtime":     runtimeName,
		"agent_name":        agent.Name,
		"child_session_id":  created.ID,
		"parent_session_id": parentSessionID,
		"agent_api_url":     agent.APIURL,
	}
	if workspace != nil {
		metadata["docker_workspace"] = dockerWorkspaceMetadata(*workspace)
	}
	return &tools.Result{
		Success:  true,
		Output:   string(body),
		Metadata: metadata,
	}, nil
}

func agentLogsCommand(agent *LocalDockerAgent) string {
	if agent.Runtime == agentdef.RuntimeHost {
		return fmt.Sprintf("tail -n 200 ~/.a2gent-data/local-agents/%s/agent.log", agent.Name)
	}
	return fmt.Sprintf("docker logs --tail 200 %s", agent.Name)
}

func agentRuntimeName(agent *LocalDockerAgent) string {
	if agent != nil && agent.Runtime != "" {
		return agent.Runtime
	}
	return agentdef.RuntimeDocker
}

func dockerDelegationLLMMetadata(agent *LocalDockerAgent) (string, string) {
	if agent == nil {
		return "", ""
	}
	provider := config.NormalizeProviderRef(agent.Labels[dockerRuntimeLLMProviderLabelKey])
	model := strings.TrimSpace(agent.Labels[dockerRuntimeLLMModelLabelKey])
	if provider == "" && agent.Health != nil && agent.Health.ProviderUsage != nil {
		provider = config.NormalizeProviderRef(agent.Health.ProviderUsage.Provider)
	}
	return provider, model
}

func dockerDelegationLLMMetadataFromDefinition(def *agentdef.Definition) (string, string) {
	if def == nil {
		return "", ""
	}
	provider := config.NormalizeProviderRef(localDockerAgentRuntimeProvider(def.LLM.Provider))
	model := strings.TrimSpace(def.LLM.Model)
	return provider, model
}

type dockerWorkspacePathMapping struct {
	ProjectID     string
	HostPath      string
	ContainerPath string
	Mode          string
}

func (s *Server) rewriteDockerDelegationTask(task string, workspace dockerWorkspaceBinding) string {
	task = strings.TrimSpace(task)
	if task == "" || workspace.Host {
		return task // host agents use real paths; nothing to rewrite
	}

	mappings := s.dockerWorkspacePathMappings(workspace)
	if len(mappings) == 0 {
		return task
	}

	rewritten := task
	sort.SliceStable(mappings, func(i, j int) bool {
		return len(mappings[i].HostPath) > len(mappings[j].HostPath)
	})
	for _, mapping := range mappings {
		if mapping.HostPath == "" || mapping.ContainerPath == "" {
			continue
		}
		rewritten = strings.ReplaceAll(rewritten, mapping.HostPath, mapping.ContainerPath)
	}

	noteLines := []string{
		"Docker delegation workspace:",
		"- You are running inside a Docker container. Host filesystem paths are not available directly.",
	}
	if len(mappings) == 1 {
		mapping := mappings[0]
		noteLines = append(noteLines, fmt.Sprintf("- Use %s as the mounted project root for this task.", mapping.ContainerPath))
		noteLines = append(noteLines, fmt.Sprintf("- The parent project root has been mapped to %s (%s).", mapping.ContainerPath, firstNonEmptyLocalAgentString(mapping.Mode, "ro")))
	} else {
		noteLines = append(noteLines, "- Mounted project roots:")
		for _, mapping := range mappings {
			if strings.TrimSpace(mapping.ProjectID) == "" || strings.TrimSpace(mapping.ContainerPath) == "" {
				continue
			}
			noteLines = append(noteLines, fmt.Sprintf("  - %s: %s (%s)", mapping.ProjectID, mapping.ContainerPath, firstNonEmptyLocalAgentString(mapping.Mode, "ro")))
		}
	}
	note := strings.Join(noteLines, "\n")
	if strings.Contains(rewritten, "Docker delegation workspace:") {
		return rewritten
	}
	return note + "\n\nTask:\n" + rewritten
}

func (s *Server) dockerWorkspacePathMappings(workspace dockerWorkspaceBinding) []dockerWorkspacePathMapping {
	if len(workspace.ProjectMounts) > 0 {
		mappings := make([]dockerWorkspacePathMapping, 0, len(workspace.ProjectMounts))
		for _, mount := range workspace.ProjectMounts {
			hostPath := absoluteCleanPath(strings.TrimSpace(mount.HostPath), strings.TrimSpace(s.config.WorkDir))
			containerPath := strings.TrimSpace(mount.ContainerPath)
			if hostPath == "" || containerPath == "" {
				continue
			}
			mappings = append(mappings, dockerWorkspacePathMapping{
				ProjectID:     strings.TrimSpace(mount.ProjectID),
				HostPath:      hostPath,
				ContainerPath: containerPath,
				Mode:          firstNonEmptyLocalAgentString(strings.TrimSpace(mount.Mode), strings.TrimSpace(workspace.Mount)),
			})
		}
		return mappings
	}

	projectID := strings.TrimSpace(workspace.ProjectID)
	if projectID == "" {
		return nil
	}
	hostPath, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		logging.Warn("Docker delegation: failed to resolve workspace path for project %s: %v", projectID, err)
		return nil
	}
	hostPath = absoluteCleanPath(hostPath, strings.TrimSpace(s.config.WorkDir))
	if hostPath == "" {
		return nil
	}
	return []dockerWorkspacePathMapping{{
		ProjectID:     projectID,
		HostPath:      hostPath,
		ContainerPath: dockerRuntimeWorkspaceRoot,
		Mode:          strings.TrimSpace(workspace.Mount),
	}}
}

func dockerWorkspaceMetadata(workspace dockerWorkspaceBinding) map[string]interface{} {
	metadata := map[string]interface{}{
		"scope": strings.TrimSpace(workspace.Scope),
		"mount": strings.TrimSpace(workspace.Mount),
	}
	if projectID := strings.TrimSpace(workspace.ProjectID); projectID != "" {
		metadata["project_id"] = projectID
		metadata["container_path"] = dockerRuntimeWorkspaceRoot
	}
	if len(workspace.ProjectMounts) > 0 {
		mounts := make([]map[string]string, 0, len(workspace.ProjectMounts))
		for _, mount := range workspace.ProjectMounts {
			mounts = append(mounts, map[string]string{
				"project_id":     strings.TrimSpace(mount.ProjectID),
				"container_path": strings.TrimSpace(mount.ContainerPath),
				"mode":           strings.TrimSpace(mount.Mode),
			})
		}
		metadata["mounts"] = mounts
	}
	return metadata
}

func postLocalDockerAgentChatStream(ctx context.Context, client *nethttp.Client, url string, payload ChatRequest, onEvent func(ChatStreamEvent)) (ChatResponse, error) {
	return postLocalDockerAgentChatStreamWithHeaders(ctx, client, url, payload, nil, onEvent)
}

func postLocalDockerAgentChatStreamWithHeaders(ctx context.Context, client *nethttp.Client, url string, payload ChatRequest, headers nethttp.Header, onEvent func(ChatStreamEvent)) (ChatResponse, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return ChatResponse{}, err
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return ChatResponse{}, err
	}
	for name, values := range headers {
		req.Header[name] = append([]string(nil), values...)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, dockerDelegationStreamBodyLimit))
		msg := strings.TrimSpace(string(respBody))
		if msg == "" {
			msg = resp.Status
		}
		return ChatResponse{}, fmt.Errorf("POST %s failed: %s", url, msg)
	}

	var chatResp ChatResponse
	reader := bufio.NewReader(resp.Body)
	sawEvent := false
	lastType := ""
	for {
		line, readErr := reader.ReadString('\n')
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			sawEvent = true
			var event ChatStreamEvent
			if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
				return chatResp, fmt.Errorf("failed to decode stream event from %s: %w", url, err)
			}
			lastType = strings.TrimSpace(event.Type)
			applyDockerDelegationStreamEvent(&chatResp, event)
			if onEvent != nil {
				onEvent(event)
			}
			switch event.Type {
			case "done":
				return chatResp, nil
			case "error":
				message := strings.TrimSpace(event.Error)
				if message == "" {
					message = "sub-agent stream failed"
				}
				return chatResp, errors.New(message)
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		logging.Warn("Agent stream %s broke: %v", url, readErr)
		if ctx.Err() != nil {
			return chatResp, readErr
		}
		return chatResp, fmt.Errorf("the agent process stopped before finishing, its saved progress is kept (%w)", readErr)
	}

	if sawEvent {
		if recovered, recoverErr := recoverLocalDockerAgentChatResponse(ctx, client, url, &chatResp); recoverErr == nil {
			if strings.TrimSpace(recovered.Content) != "" || isTerminalLocalAgentStatus(recovered.Status) {
				if strings.TrimSpace(recovered.Status) == string(session.StatusFailed) {
					message := strings.TrimSpace(recovered.Content)
					if message == "" {
						message = "sub-agent failed before the stream sent a terminal event"
					}
					return recovered, errors.New(message)
				}
				return recovered, nil
			}
		}
		return chatResp, fmt.Errorf("stream from %s ended before terminal event (last event=%s status=%s)", url, firstNonEmptyLocalAgentString(lastType, "unknown"), firstNonEmptyLocalAgentString(chatResp.Status, "unknown"))
	}
	return chatResp, fmt.Errorf("stream from %s ended without events", url)
}

func recoverLocalDockerAgentChatResponse(ctx context.Context, client *nethttp.Client, streamURL string, fallback *ChatResponse) (ChatResponse, error) {
	sessionURL := strings.TrimSuffix(streamURL, "/chat/stream")
	if sessionURL == streamURL {
		return ChatResponse{}, fmt.Errorf("stream URL does not end with /chat/stream")
	}
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, sessionURL, nil)
	if err != nil {
		return ChatResponse{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, dockerDelegationStreamBodyLimit))
		return ChatResponse{}, fmt.Errorf("GET %s failed: %s", sessionURL, firstNonEmptyLocalAgentString(strings.TrimSpace(string(body)), resp.Status))
	}
	var sess SessionResponse
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		return ChatResponse{}, err
	}
	recovered := ChatResponse{
		Status:   sess.Status,
		Messages: sess.Messages,
	}
	if fallback != nil {
		recovered.Usage = fallback.Usage
	}
	recovered.Content = lastLocalAgentAssistantContent(sess.Messages)
	return recovered, nil
}

func lastLocalAgentAssistantContent(messages []MessageResponse) string {
	for i := len(messages) - 1; i >= 0 && !startsDirectAgentTurn(messages[i]); i-- {
		if messages[i].Role == "assistant" && !isContextSummary(messages[i]) && strings.TrimSpace(messages[i].Content) != "" {
			return strings.TrimSpace(messages[i].Content)
		}
	}
	return ""
}

func isTerminalLocalAgentStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case string(session.StatusCompleted), string(session.StatusFailed), string(session.StatusDismissed), string(session.StatusPaused), string(session.StatusInputRequired), string(session.StatusWaitingExternal):
		return true
	default:
		return false
	}
}

func applyDockerDelegationStreamEvent(resp *ChatResponse, event ChatStreamEvent) {
	if resp == nil {
		return
	}
	if status := strings.TrimSpace(event.Status); status != "" {
		resp.Status = status
	}
	if len(event.Messages) > 0 {
		resp.Messages = event.Messages
	}
	// A failed turn reports usage without its interrupted call, so live totals win.
	if event.Usage != nil && (event.Type != "error" || event.Usage.InputTokens >= resp.Usage.InputTokens) {
		resp.Usage = *event.Usage
	}
	if event.Type == "done" {
		resp.Content = event.Content
	}
}

func (s *Server) logDockerDelegationStreamEvent(agentName string, childSessionID string, event ChatStreamEvent) {
	switch event.Type {
	case "status":
		logging.Info("Docker agent delegation status: container=%s child=%s status=%s", agentName, childSessionID, firstNonEmptyLocalAgentString(event.Status, "unknown"))
	case "tool_executing":
		logging.Info("Docker agent delegation tool started: container=%s child=%s step=%d tools=%s", agentName, childSessionID, event.Step, streamToolCallNames(event.ToolCalls))
	case "tool_completed":
		logging.Info("Docker agent delegation tool completed: container=%s child=%s step=%d status=%s", agentName, childSessionID, event.Step, firstNonEmptyLocalAgentString(event.Status, "unknown"))
	case "input_required":
		logging.Warn("Docker agent delegation needs input: container=%s child=%s status=%s", agentName, childSessionID, firstNonEmptyLocalAgentString(event.Status, "input_required"))
	case "error":
		logging.Warn("Docker agent delegation stream error: container=%s child=%s error=%s", agentName, childSessionID, truncateForLog(event.Error, 300))
	case "done":
		logging.Info("Docker agent delegation completed: container=%s child=%s status=%s response_chars=%d", agentName, childSessionID, firstNonEmptyLocalAgentString(event.Status, "unknown"), len(event.Content))
	}
}

func (s *Server) reportDockerDelegationStreamProgress(ctx context.Context, agent *LocalDockerAgent, childSessionID string, workspace *dockerWorkspaceBinding, event ChatStreamEvent) {
	status := strings.TrimSpace(event.Type)
	content := ""
	extra := map[string]interface{}{
		"child_event_type": status,
	}

	switch event.Type {
	case "status":
		status = "child_status"
		extra["child_status"] = strings.TrimSpace(event.Status)
		content = fmt.Sprintf("Sub-agent status: %s", firstNonEmptyLocalAgentString(strings.TrimSpace(event.Status), "unknown"))
	case "tool_executing":
		status = "child_tool_executing"
		toolNames := streamToolCallNames(event.ToolCalls)
		extra["child_step"] = event.Step
		extra["child_tool_calls"] = toolNames
		content = fmt.Sprintf("Sub-agent running tool: %s", toolNames)
	case "tool_completed":
		status = "child_tool_completed"
		extra["child_step"] = event.Step
		extra["child_status"] = strings.TrimSpace(event.Status)
		content = "Sub-agent tool completed."
	case "input_required":
		status = "child_input_required"
		extra["child_status"] = strings.TrimSpace(event.Status)
		content = "Sub-agent is waiting for input."
	case "error":
		status = "child_error"
		extra["child_error"] = strings.TrimSpace(event.Error)
		content = "Sub-agent stream failed: " + truncateForLog(event.Error, 300)
	case "done":
		status = "child_done"
		extra["child_status"] = strings.TrimSpace(event.Status)
		content = "Sub-agent completed. Preparing final response."
	default:
		return
	}

	s.reportDockerDelegationToolProgress(ctx, agent, childSessionID, workspace, status, content, extra)
}

func (s *Server) reportDockerDelegationToolProgress(ctx context.Context, agent *LocalDockerAgent, childSessionID string, workspace *dockerWorkspaceBinding, status string, content string, extra map[string]interface{}) {
	if agent == nil {
		return
	}
	metadata := map[string]interface{}{
		"agent_runtime":    agentRuntimeName(agent),
		"agent_name":       agent.Name,
		"child_session_id": childSessionID,
		"progress_pending": true,
	}
	if strings.TrimSpace(agent.APIURL) != "" {
		metadata["agent_api_url"] = agent.APIURL
	}
	if workspace != nil {
		metadata["docker_workspace"] = dockerWorkspaceMetadata(*workspace)
	}
	for key, value := range extra {
		metadata[key] = value
	}
	tools.ReportProgress(ctx, tools.ProgressEvent{
		ToolName: "delegate_to_agent",
		Status:   strings.TrimSpace(status),
		Content:  strings.TrimSpace(content),
		Metadata: metadata,
	})
}

var _ tools.Tool = (*delegateToAgentTool)(nil)
