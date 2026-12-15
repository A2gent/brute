package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func TestAutoReadOnlyToolDefinitions(t *testing.T) {
	ag := newSelectionAgent(t, nil)
	for _, name := range []string{"git_commit", "git_push", "bitbucket_create_pull_request", "telegram_send_message", "fetch_url", "classify", "relevance_gate", "project_session_history"} {
		ag.toolManager.Register(namedTool{name})
	}
	sess := session.New("test")
	sess.Metadata[session.RunModeReadOnlyKey] = true
	// Group expansion, including unknown MCP tools, must not broaden write permissions.
	sess.Metadata[metadataToolGroups] = tools.ToolGroupNames()
	names := toolNames(ag, sess)
	want := map[string]bool{"read": true, "grep": true, "find_files": true, "man": true, "context_retrieve": true, requestWriteToolName: true}
	for name := range want {
		if !names[name] {
			t.Errorf("read-only tool missing: %s", name)
		}
	}
	for name := range names {
		if !want[name] {
			t.Errorf("read-only set must stay minimal, got extra tool: %s", name)
		}
	}
	delete(sess.Metadata, session.RunModeReadOnlyKey)
	if names := toolNames(ag, sess); names[requestWriteToolName] || !names["write"] || !names["bash"] || !names["parallel"] {
		t.Fatalf("manual tools changed: %v", names)
	}
}

func TestAutoReadOnlyExtraToolsComeFromAgentAllowlist(t *testing.T) {
	ag := newSelectionAgent(t, nil)
	for _, name := range []string{"fetch_url", "classify", "git_commit"} {
		ag.toolManager.Register(namedTool{name})
	}
	ag.config.ReadOnlyExtraTools = []string{"fetch_url", "parallel", "bash", "git_commit"}
	sess := session.New("test")
	sess.Metadata[session.RunModeReadOnlyKey] = true
	names := toolNames(ag, sess)
	for _, name := range []string{"fetch_url", "parallel", "read"} {
		if !names[name] {
			t.Errorf("allowlisted read-only tool missing: %s", name)
		}
	}
	for _, name := range []string{"classify", "pipeline", "bash", "git_commit", "write"} {
		if names[name] {
			t.Errorf("allowlist must not expose %s in read-only mode", name)
		}
	}
}

func TestReadOnlyExecutionGuardBlocksHiddenAndNestedWrites(t *testing.T) {
	manager := tools.NewManager(t.TempDir())
	manager.Register(requestWriteTool{})
	var requested atomic.Bool
	ctx := readOnlyExecutionContext(context.Background(), &requested, []string{"parallel", "pipeline"})
	for _, call := range []struct{ name, input string }{
		{"write", `{"path":"unsafe","content":"oops"}`},
		{"functions.write", `{"path":"unsafe","content":"oops"}`},
		{"parallel", `{"steps":[{"tool":"functions.write","args":{"path":"unsafe","content":"oops"}}]}`},
		{"pipeline", `{"steps":[{"tool":"write","args":{"path":"unsafe","content":"oops"}}]}`},
	} {
		result, err := manager.Execute(ctx, call.name, json.RawMessage(call.input))
		if err == nil && result != nil && result.Success && !strings.Contains(result.Output, "request_write") {
			t.Fatalf("unsafe execution accepted: %s %+v", call.name, result)
		}
	}
	if _, err := manager.Execute(ctx, requestWriteToolName, json.RawMessage(`{}`)); err != nil || !requested.Load() {
		t.Fatalf("write request failed: %v", err)
	}
}

func TestAutoReadOnlyRequestsSerialEscalation(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sm := session.NewManager(store)
	sess, err := sm.Create("test")
	if err != nil {
		t.Fatal(err)
	}
	projectID := "project-one"
	sess.ProjectID = &projectID
	sess.Metadata[session.RunModeReadOnlyKey] = true
	sess.Metadata[session.RunModeDecisionKey] = session.RunModeDecision{Label: "read_only", Confidence: .99, Source: "jev"}
	sess.AddUserMessage("Analyze this")
	mock := &mockStreamingLLM{response: &llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: "escalate", Name: requestWriteToolName, Input: `{}`}}}}
	ag := New(Config{MaxSteps: 3}, mock, tools.NewManager(t.TempDir()), sm)
	if _, _, err := ag.Run(context.Background(), sess, "Analyze this"); err != nil {
		t.Fatal(err)
	}
	fresh, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != session.StatusQueued || !fresh.WriteRequested() || !fresh.IsAutoReadOnly() || fresh.Metadata["queue_mode"] != "serial" || fresh.Metadata["queue_auto_start"] != true || *fresh.ProjectID != projectID {
		t.Fatalf("escalation not queued safely: %+v", fresh)
	}
	for _, message := range fresh.Messages {
		if message.Metadata["run_mode_notice"] == true {
			t.Fatal("queue escalation should not add a synthetic assistant notice")
		}
	}
	request := ag.buildRequest(context.Background(), fresh)
	if last := request.Messages[len(request.Messages)-1]; last.Role != "tool" || len(last.ToolResults) != 1 {
		t.Fatalf("UI notice leaked into model transcript: %+v", last)
	}
}

func TestAutoReadOnlyNativeProvidersQueue(t *testing.T) {
	for _, provider := range []string{"anthropic", "anthropic:custom", "kimi_cli", "cursor", "fallback_chain"} {
		t.Run(provider, func(t *testing.T) {
			store, err := storage.NewSQLiteStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			sm := session.NewManager(store)
			sess, err := sm.Create("test")
			if err != nil {
				t.Fatal(err)
			}
			sess.Metadata[session.RunModeReadOnlyKey] = true
			sess.AddUserMessage("Analyze")
			ag := New(Config{Provider: provider}, nil, tools.NewManager(t.TempDir()), sm)
			if _, _, err := ag.Run(context.Background(), sess, "Analyze"); err != nil {
				t.Fatal(err)
			}
			if sess.Status != session.StatusQueued || !sess.WriteRequested() {
				t.Fatal("unguarded native provider was not queued")
			}
		})
	}
}

func TestAutoReadOnlyHostNativeToolProvidersQueue(t *testing.T) {
	native := func(provider string) bool { return provider == "google" }
	for _, tc := range []struct {
		name       string
		provider   string
		transition string
	}{{"direct", "google", ""}, {"transition target", "openai", "google"}} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := storage.NewSQLiteStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			sm := session.NewManager(store)
			sess, err := sm.Create("test")
			if err != nil {
				t.Fatal(err)
			}
			sess.Metadata[session.RunModeReadOnlyKey] = true
			sess.AddUserMessage("Analyze")
			if tc.transition != "" {
				transition, err := session.NewProviderTransition("native-transition", session.ProviderEndpoint{Provider: tc.provider, Model: "source"}, session.ProviderEndpoint{Provider: tc.transition, Model: "native"}, "manual", "")
				if err != nil {
					t.Fatal(err)
				}
				session.PutProviderTransition(sess, transition)
			}
			ag := New(Config{Provider: tc.provider, HasNativeTools: native}, nil, tools.NewManager(t.TempDir()), sm)
			if _, _, err := ag.Run(context.Background(), sess, "Analyze"); err != nil {
				t.Fatal(err)
			}
			if sess.Status != session.StatusQueued || !sess.WriteRequested() {
				t.Fatal("host-flagged native provider was not queued")
			}
		})
	}
}

func TestAutoReadOnlyQueuesBeforeNativeTransitionCompaction(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sm := session.NewManager(store)
	sess, err := sm.Create("test")
	if err != nil {
		t.Fatal(err)
	}
	sess.Metadata[session.RunModeReadOnlyKey] = true
	sess.AddUserMessage("Analyze")
	transition, err := session.NewProviderTransition("native-transition", session.ProviderEndpoint{Provider: "openai", Model: "source"}, session.ProviderEndpoint{Provider: "anthropic", Model: "native"}, "manual", "")
	if err != nil {
		t.Fatal(err)
	}
	session.PutProviderTransition(sess, transition)
	// A nil resolver/client ensures no transition compaction or native request is invoked.
	ag := New(Config{Provider: "openai"}, nil, tools.NewManager(t.TempDir()), sm)
	if _, _, err := ag.Run(context.Background(), sess, "Analyze"); err != nil {
		t.Fatal(err)
	}
	if sess.Status != session.StatusQueued || !sess.WriteRequested() {
		t.Fatal("native transition was not queued")
	}
}

// Inject from inside request_write so the live DB changes after the loop saves
// its tool-call message but before it saves the escalation.
type noteDuringWriteRequestTool struct {
	requestWriteTool
	manager *session.Manager
	status  session.Status
}

func (t noteDuringWriteRequestTool) Execute(ctx context.Context, input json.RawMessage) (*tools.Result, error) {
	fresh, err := t.manager.Get(ctx.Value("session_id").(string))
	if err != nil {
		return nil, err
	}
	fresh.AddUserMessageWithImagesAndMetadata("Keep the public API unchanged", nil, map[string]interface{}{"injected_during_run": true})
	fresh.TaskProgress = "- [x] Read the API"
	fresh.SetStatus(t.status)
	if err := t.manager.Save(fresh); err != nil {
		return nil, err
	}
	return t.requestWriteTool.Execute(ctx, input)
}

func TestAutoReadOnlyEscalationPreservesLiveState(t *testing.T) {
	for _, status := range []session.Status{session.StatusRunning, session.StatusInputRequired, session.StatusWaitingExternal} {
		t.Run(string(status), func(t *testing.T) {
			store, err := storage.NewSQLiteStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			sm := session.NewManager(store)
			sess, err := sm.Create("test")
			if err != nil {
				t.Fatal(err)
			}
			sess.Metadata[session.RunModeReadOnlyKey] = true
			sess.AddUserMessage("Analyze this")
			mock := &MockLLM{Response: &llm.ChatResponse{ToolCalls: []llm.ToolCall{{ID: "escalate", Name: requestWriteToolName, Input: `{}`}}}}
			manager := tools.NewManager(t.TempDir())
			ag := New(Config{MaxSteps: 3}, mock, manager, sm)
			manager.Register(noteDuringWriteRequestTool{manager: sm, status: status})
			if _, _, err := ag.Run(context.Background(), sess, "Analyze this"); err != nil {
				t.Fatal(err)
			}
			fresh, err := sm.Get(sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := status
			if status == session.StatusRunning {
				wantStatus = session.StatusQueued
			}
			if fresh.Status != wantStatus || fresh.TaskProgress != "- [x] Read the API" {
				t.Fatalf("live state overwritten: status=%s progress=%q", fresh.Status, fresh.TaskProgress)
			}
			for _, msg := range fresh.Messages {
				if msg.Role == "user" && msg.Content == "Keep the public API unchanged" && msg.Metadata["injected_during_run"] == true {
					return
				}
			}
			t.Fatal("user note injected during request_write was lost")
		})
	}
}

func TestReadOnlyGuardPointsToReadAlternativesFirst(t *testing.T) {
	var requested atomic.Bool
	ctx := readOnlyExecutionContext(context.Background(), &requested, nil)
	_, err := tools.NewManager(t.TempDir()).Execute(ctx, "bash", json.RawMessage(`{"command":"ls"}`))
	if err == nil {
		t.Fatal("bash must be blocked in read-only mode")
	}
	message := err.Error()
	alternatives := strings.Index(message, "find_files, grep, read")
	escalation := strings.Index(message, "request_write")
	if !strings.HasPrefix(message, "bash is unavailable in read-only mode") || alternatives < 0 || escalation < alternatives {
		t.Fatalf("guard must name read-only alternatives before request_write: %q", message)
	}
}

func TestSystemPromptForToolsReceivesFinalDefinitions(t *testing.T) {
	var seen []string
	ag := newSelectionAgent(t, nil)
	ag.config.SystemPrompt = "static prompt"
	ag.config.SystemPromptForTools = func(_ *session.Session, defs []llm.ToolDefinition) string {
		seen = seen[:0]
		for _, def := range defs {
			seen = append(seen, def.Name)
		}
		return "prompt for " + strings.Join(seen, ",")
	}
	sess := session.New("test")
	sess.Metadata[session.RunModeReadOnlyKey] = true
	request := ag.buildRequest(context.Background(), sess)
	sent := make([]string, 0, len(request.Tools))
	for _, def := range request.Tools {
		sent = append(sent, def.Name)
	}
	if strings.Join(seen, ",") != strings.Join(sent, ",") {
		t.Fatalf("prompt saw %v, model received %v", seen, sent)
	}
	if !strings.HasPrefix(request.SystemPrompt, "prompt for "+strings.Join(sent, ",")) {
		t.Fatalf("system prompt not rendered from final tools: %q", request.SystemPrompt)
	}
	for _, name := range seen {
		if name == "bash" || name == "write" {
			t.Fatalf("read-only prompt received write tool %s", name)
		}
	}

	if estimated := ag.currentSystemPrompt(sess); estimated != "prompt for "+strings.Join(sent, ",") {
		t.Fatalf("context estimates must use the prompt the model receives, got %q", estimated)
	}

	ag.config.SystemPromptForTools = func(*session.Session, []llm.ToolDefinition) string { return " " }
	if prompt := ag.buildRequest(context.Background(), sess).SystemPrompt; !strings.HasPrefix(prompt, "static prompt") || strings.Contains(prompt, "prompt for") {
		t.Fatalf("empty tool prompt must fall back to static prompt, got %q", prompt)
	}
	ag.config.SystemPromptForTools = nil
	if estimated := ag.currentSystemPrompt(sess); estimated != "static prompt" {
		t.Fatalf("agents without a tool-derived prompt must estimate with the static one, got %q", estimated)
	}
}

func TestReadOnlyGuardBlocksOptInToolsByDefault(t *testing.T) {
	var requested atomic.Bool
	ctx := readOnlyExecutionContext(context.Background(), &requested, nil)
	for _, name := range []string{"parallel", "pipeline", "classify", "glob", "fetch_url"} {
		if _, err := tools.NewManager(t.TempDir()).Execute(ctx, name, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "unavailable in read-only mode") {
			t.Errorf("%s must be blocked without an agent allowlist, got %v", name, err)
		}
	}
}

func TestAutoReadOnlySkipsToolGroupSelectionUntilEscalation(t *testing.T) {
	client, calls := fakeJev(t, http.StatusOK, "browser")
	ag := newSelectionAgent(t, client)
	sess := session.New("test")
	sess.Metadata[session.RunModeReadOnlyKey] = true
	sess.AddUserMessage("open example.com")
	ag.ensureToolGroups(context.Background(), sess)
	if *calls != 0 {
		t.Fatalf("read-only run must not call the tool-group classifier, calls=%d", *calls)
	}
	if _, ok := sess.Metadata[metadataToolGroups]; ok {
		t.Fatalf("read-only run must not store tool groups: %v", sess.Metadata[metadataToolGroups])
	}
	sess.AddAssistantMessage("Need write access", nil)
	delete(sess.Metadata, session.RunModeReadOnlyKey)
	ag.ensureToolGroups(context.Background(), sess)
	if *calls != 1 {
		t.Fatalf("escalated run must select tool groups once, calls=%d", *calls)
	}
	if groups := stringList(sess.Metadata[metadataToolGroups]); strings.Join(groups, ",") != "browser" {
		t.Fatalf("escalated run groups = %v", groups)
	}
}
