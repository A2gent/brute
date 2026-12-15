package http

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func newGuidanceTestServer(t *testing.T) *Server {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return NewServer(config.DefaultConfig(), nil, tools.NewManager("."), session.NewManager(store), store, speechcache.New(0), 0)
}

func TestResolveBuiltInToolsGuidanceKeepsOnlyToolHints(t *testing.T) {
	server := newGuidanceTestServer(t)

	guidance, usingDefault := server.resolveBuiltInToolsGuidance(map[string]string{})
	if !usingDefault {
		t.Fatalf("expected built-in default guidance flag")
	}
	for _, want := range []string{server.toolManager.PromptHint("man"), server.toolManager.PromptHint("wait_until")} {
		if want == "" || !strings.Contains(guidance, want) {
			t.Fatalf("expected tool hint %q, got: %q", want, guidance)
		}
	}
	for _, unwanted := range []string{"Available built-in tools:", "Available integration tools:", "- question", "- man", "- youtube_transcript", "Ask the user a question when"} {
		if strings.Contains(guidance, unwanted) {
			t.Fatalf("native tool schemas already carry names and descriptions, did not expect %q in: %q", unwanted, guidance)
		}
	}
}

func TestResolveBuiltInToolsGuidanceRespectsDisabledTools(t *testing.T) {
	server := newGuidanceTestServer(t)

	guidance, _ := server.resolveBuiltInToolsGuidance(map[string]string{
		disabledToolsSettingKey: `["wait_until"]`,
	})
	if strings.Contains(guidance, server.toolManager.PromptHint("wait_until")) {
		t.Fatalf("did not expect disabled wait_until hint in guidance, got: %q", guidance)
	}
	if !strings.Contains(guidance, server.toolManager.PromptHint("man")) {
		t.Fatalf("expected man hint to remain visible, got: %q", guidance)
	}
}

func readOnlyPromptTestServer(t *testing.T) (*Server, *storage.SQLiteStore, *session.Session) {
	t.Helper()
	server, store := newUnifiedAgentsTestServer(t)
	now := time.Now()
	yaml := "version: \"1\"\nagent:\n  id: reviewer\n  name: Reviewer\nruntime:\n  type: host\n"
	if err := store.SaveAgentDefinition(&storage.AgentDefinitionRecord{ID: "reviewer", Name: "Reviewer", Runtime: "host", DefinitionYAML: yaml, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIntegration(&storage.Integration{ID: "jira-1", Provider: "jira", Name: "Work Jira", Mode: "duplex", Enabled: true, Config: map[string]string{}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIntegration(&storage.Integration{ID: "exa-1", Provider: "exa", Name: "Exa Search", Mode: "duplex", Enabled: true, Config: map[string]string{}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	settings, _ := store.GetSettings()
	settings[a2aFavoriteAgentsSettingKey] = `[{"id":"ext-1","name":"External Helper"}]`
	if err := store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	return server, store, sess
}

func promptDefs(names ...string) []llm.ToolDefinition {
	defs := make([]llm.ToolDefinition, 0, len(names))
	for _, name := range names {
		defs = append(defs, llm.ToolDefinition{Name: name})
	}
	return defs
}

func TestBuiltInToolsGuidanceHintsOnlyToolsSentToModel(t *testing.T) {
	server, _, _ := readOnlyPromptTestServer(t)
	toolSet := newPromptToolSet(promptDefs("read", "grep", "man", "request_write", "exa_search"), true)

	guidance, _ := server.resolveBuiltInToolsGuidanceForTools(map[string]string{}, toolSet)
	if guidance != server.toolManager.PromptHint("man") {
		t.Fatalf("expected only the man hint, got: %q", guidance)
	}
	for _, unwanted := range []string{"- read", "- bash", "- delegate_to_agent", "wait_until", "wait_for_agent"} {
		if strings.Contains(guidance, unwanted) {
			t.Fatalf("did not expect %q in guidance for tools that were not sent, got: %q", unwanted, guidance)
		}
	}

	withWait, _ := server.resolveBuiltInToolsGuidanceForTools(map[string]string{}, newPromptToolSet(promptDefs("wait_until"), false))
	waitHint := server.toolManager.PromptHint("wait_until")
	if waitHint == "" || !strings.Contains(withWait, waitHint) || strings.Contains(withWait, "wait_for_agent") || strings.Contains(withWait, "`man`") {
		t.Fatalf("expected wait_until guidance without wait_for_agent and man, got: %q", withWait)
	}
}

func TestSystemPromptDependentBlocksFollowSentTools(t *testing.T) {
	server, store, sess := readOnlyPromptTestServer(t)
	settings, _ := store.GetSettings()

	readOnly := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read", "grep", "exa_search", "request_write"), true)).CombinedPrompt
	if !strings.Contains(readOnly, agent.ReadOnlyRunPromptNotice) {
		t.Fatalf("expected read-only notice, got: %s", readOnly)
	}
	for _, unwanted := range []string{availableConfiguredAgentsPromptHeader, "- reviewer - Reviewer", "Available external agents for delegation:", "Work Jira", "(MCP servers)"} {
		if strings.Contains(readOnly, unwanted) {
			t.Fatalf("did not expect %q in read-only prompt: %s", unwanted, readOnly)
		}
	}
	if !strings.Contains(readOnly, "Exa Search (exa/duplex)") {
		t.Fatalf("expected integration whose tool is sent, got: %s", readOnly)
	}

	full := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read", "bash", "delegate_to_agent", "delegate_to_external_agent", "jira_query", "exa_search"), false)).CombinedPrompt
	if strings.Contains(full, agent.ReadOnlyRunPromptNotice) {
		t.Fatalf("did not expect read-only notice in write run: %s", full)
	}
	for _, want := range []string{"- reviewer - Reviewer", "Available external agents for delegation:", "Work Jira (jira/duplex)"} {
		if !strings.Contains(full, want) {
			t.Fatalf("expected %q when its tools are sent, got: %s", want, full)
		}
	}
}

func TestSystemPromptForToolsRebuildsSnapshotWhenToolSetChanges(t *testing.T) {
	server, store, sess := readOnlyPromptTestServer(t)
	sess.Metadata[session.RunModeReadOnlyKey] = true
	if _, err := server.buildSystemPromptForSession(sess); err != nil {
		t.Fatal(err)
	}

	readOnlyDefs := promptDefs("read", "grep", "request_write")
	prompt := server.systemPromptForTools(sess, readOnlyDefs)
	if !strings.Contains(prompt, agent.ReadOnlyRunPromptNotice) || strings.Contains(prompt, "- reviewer - Reviewer") {
		t.Fatalf("read-only prompt must describe only sent tools: %s", prompt)
	}
	if again := server.systemPromptForTools(sess, readOnlyDefs); again != prompt {
		t.Fatalf("unchanged tool set must reuse the cached prompt")
	}
	raw, err := store.GetSystemPromptSnapshot(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var persisted systemPromptSnapshot
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(persisted.CombinedPrompt) != prompt || !persisted.ReadOnly || strings.Join(persisted.ToolNames, ",") != "grep,read,request_write" {
		t.Fatalf("persisted snapshot must match what was sent: %+v", persisted)
	}

	delete(sess.Metadata, session.RunModeReadOnlyKey)
	writePrompt := server.systemPromptForTools(sess, promptDefs("read", "bash", "delegate_to_agent"))
	if strings.Contains(writePrompt, agent.ReadOnlyRunPromptNotice) || !strings.Contains(writePrompt, "- reviewer - Reviewer") {
		t.Fatalf("write grant must rebuild the prompt for the new tool set: %s", writePrompt)
	}
}

func TestSessionPromptToolSetMatchesAgentReadOnlyFilter(t *testing.T) {
	server, _, sess := readOnlyPromptTestServer(t)
	sess.Metadata[session.RunModeReadOnlyKey] = true
	toolSet := server.sessionPromptToolSet(sess)
	if !toolSet.isReadOnly() || toolSet.has("bash") || toolSet.has("delegate_to_agent") || toolSet.has("wait_until") || !toolSet.has("read") {
		t.Fatalf("session prompt tool set must apply the read-only filter: %v", toolSet.names)
	}
	prompt, err := server.buildSystemPromptForSession(sess)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, agent.ReadOnlyRunPromptNotice) || strings.Contains(prompt, "\n- bash\n") || strings.Contains(prompt, server.toolManager.PromptHint("wait_until")) {
		t.Fatalf("pre-run prompt must already describe the read-only tool set: %s", prompt)
	}
}
