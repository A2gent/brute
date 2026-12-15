package http

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

var promptOutlineMarkers = map[string]string{
	globalSystemPromptBlockType:           "Global instructions (apply to every agent):",
	builtInToolsInstructionBlockType:      "Built-in tools guidance:",
	textInstructionBlockType:              "(text):\nAlways write tests.",
	routerRulesBlockType:                  "Automatic router rules are stored in",
	externalAgentsBlockType:               "Available external agents for delegation:",
	integrationSkillsInstructionBlockType: "Enabled integrations:",
	projectDatabasesBlockType:             "Configured Project Databases:",
	subAgentsBlockType:                    availableConfiguredAgentsPromptHeader,
	environmentContextBlockType:           "Environment context:",
	worktreeBlockType:                     "git worktree",
	runModeInstructionBlockType:           agent.ReadOnlyRunPromptNotice,
	enabledToolsBlockType:                 enabledToolsDeltaHeader,
}

func promptOutline(prompt string) []string {
	type position struct {
		id    string
		index int
	}
	found := make([]position, 0, len(promptOutlineMarkers))
	for id, marker := range promptOutlineMarkers {
		if index := strings.Index(prompt, marker); index >= 0 {
			found = append(found, position{id: id, index: index})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].index < found[j].index })
	outline := make([]string, 0, len(found))
	for _, entry := range found {
		outline = append(outline, entry.id)
	}
	return outline
}

func assertPromptOutline(t *testing.T, prompt string, want ...string) {
	t.Helper()
	if got := promptOutline(prompt); !reflect.DeepEqual(got, want) {
		t.Fatalf("prompt sections\n got: %v\nwant: %v\n\n%s", got, want, prompt)
	}
}

func goldenPromptTestServer(t *testing.T) (*Server, *storage.SQLiteStore, *session.Session) {
	t.Helper()
	server, store, sess := readOnlyPromptTestServer(t)
	now := time.Now()
	projectID := "project-golden"
	projectRoot := t.TempDir()
	if err := store.SaveProject(&storage.Project{ID: projectID, Name: "Golden", Folder: &projectRoot, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveProjectDatabase(&storage.ProjectDatabase{ID: "db-1", ProjectID: projectID, Name: "orders", Engine: "postgres", DSN: "postgres://localhost/app", Environment: "staging", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	settings, _ := store.GetSettings()
	settings[globalSystemPromptSettingKey] = "Answer briefly."
	settings[agentInstructionBlocksSettingKey] = `[{"type":"text","value":"Always write tests."}]`
	if err := store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	server.config.Providers[string(config.ProviderAutoRouter)] = config.Provider{RouterProvider: "lmstudio"}
	sess.ProjectID = &projectID
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	return server, store, sess
}

func composeGoldenPrompt(t *testing.T, server *Server, store *storage.SQLiteStore, sess *session.Session, readOnly bool, toolNames ...string) *systemPromptSnapshot {
	t.Helper()
	settings, err := store.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs(toolNames...), readOnly))
	if snapshot == nil {
		t.Fatal("missing snapshot")
	}
	return snapshot
}

func TestGoldenPromptMainAgentFull(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	snapshot := composeGoldenPrompt(t, server, store, sess, false,
		"read", "edit", "bash", "man", "wait_until", "wait_for_agent", "sql_query", "delegate_to_agent", "delegate_to_external_agent", "jira_query", "exa_search")

	assertPromptOutline(t, snapshot.CombinedPrompt,
		globalSystemPromptBlockType,
		builtInToolsInstructionBlockType,
		textInstructionBlockType,
		externalAgentsBlockType,
		integrationSkillsInstructionBlockType,
		projectDatabasesBlockType,
		subAgentsBlockType,
		environmentContextBlockType,
	)
	for _, name := range []string{"man", "wait_until", "wait_for_agent"} {
		hint := server.toolManagerForSession(sess).PromptHint(name)
		if hint == "" || !strings.Contains(snapshot.CombinedPrompt, hint) {
			t.Fatalf("expected the %s tool to contribute its own hint %q:\n%s", name, hint, snapshot.CombinedPrompt)
		}
	}
	for _, want := range []string{"Work Jira (jira/duplex)", "Exa Search (exa/duplex)", "- reviewer - Reviewer", "Name: orders"} {
		if !strings.Contains(snapshot.CombinedPrompt, want) {
			t.Fatalf("expected %q in the full prompt:\n%s", want, snapshot.CombinedPrompt)
		}
	}
	total := 0
	for _, block := range snapshot.Blocks {
		if block.ResolvedContent != "" && block.EstimatedTokens <= 0 {
			t.Fatalf("block %s lost its token estimate: %+v", block.Type, block)
		}
		total += block.EstimatedTokens
	}
	if total <= 0 || snapshot.CombinedEstimated < total {
		t.Fatalf("combined estimate %d must cover the per-block estimates %d", snapshot.CombinedEstimated, total)
	}
}

func TestGoldenPromptAutoReadOnly(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	snapshot := composeGoldenPrompt(t, server, store, sess, true, "read", "grep", "exa_search", "request_write")

	assertPromptOutline(t, snapshot.CombinedPrompt,
		globalSystemPromptBlockType,
		textInstructionBlockType,
		integrationSkillsInstructionBlockType,
		environmentContextBlockType,
		runModeInstructionBlockType,
	)
	for _, unwanted := range []string{"Work Jira", "- reviewer - Reviewer", "Name: orders", "wait_until", "`man`", "router_rules"} {
		if strings.Contains(snapshot.CombinedPrompt, unwanted) {
			t.Fatalf("read-only prompt must not mention %q:\n%s", unwanted, snapshot.CombinedPrompt)
		}
	}
}

func TestGoldenPromptSubAgent(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	now := time.Now()
	subAgent := &storage.SubAgent{ID: "sa-golden", Name: "Planner", EnabledTools: []string{"read"}, InstructionBlocks: `[{"type":"text","value":"Always write tests."}]`, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveSubAgent(subAgent); err != nil {
		t.Fatal(err)
	}
	sess.Metadata["sub_agent_id"] = subAgent.ID

	toolSet := newPromptToolSet(promptDefs("read", "sql_query", "delegate_to_agent", "delegate_to_external_agent"), false)
	snapshot := server.composeSubAgentSystemPromptSnapshotForTools(subAgent, sess, toolSet)

	if !strings.HasPrefix(snapshot.CombinedPrompt, `You are a sub-agent named "Planner".`) {
		t.Fatalf("sub-agent prompt must open with its identity:\n%s", snapshot.CombinedPrompt)
	}
	assertPromptOutline(t, snapshot.CombinedPrompt,
		textInstructionBlockType,
		projectDatabasesBlockType,
		environmentContextBlockType,
	)
	if block := snapshotBlockOfType(snapshot, builtInToolsInstructionBlockType); block == nil || block.Enabled || block.ResolvedContent != subAgentBuiltInToolsBlockDoc {
		t.Fatalf("sub-agent built-in tools block must stay a base-prompt switch: %+v", block)
	}

	readOnly := server.composeSubAgentSystemPromptSnapshotForTools(subAgent, sess, newPromptToolSet(promptDefs("read", "request_write"), true))
	assertPromptOutline(t, readOnly.CombinedPrompt,
		textInstructionBlockType,
		environmentContextBlockType,
		runModeInstructionBlockType,
	)
}

func TestSubAgentBuiltInToolsRenderHintsInsteadOfNameList(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	now := time.Now()
	subAgent := &storage.SubAgent{ID: "sa-tools", Name: "Coder", InstructionBlocks: `[{"type":"builtin_tools"}]`, CreatedAt: now, UpdatedAt: now}
	if err := store.SaveSubAgent(subAgent); err != nil {
		t.Fatal(err)
	}
	snapshot := server.composeSubAgentSystemPromptSnapshotForTools(subAgent, sess, newPromptToolSet(promptDefs("read", "man", "wait_until"), false))
	for _, want := range []string{server.toolManager.PromptHint("man"), server.toolManager.PromptHint("wait_until")} {
		if want == "" || strings.Count(snapshot.CombinedPrompt, want) != 1 {
			t.Fatalf("expected hint %q exactly once:\n%s", want, snapshot.CombinedPrompt)
		}
	}
	for _, unwanted := range []string{"Available built-in tools:", "\n- read\n", "\n- bash\n"} {
		if strings.Contains(snapshot.CombinedPrompt, unwanted) {
			t.Fatalf("tool schemas already list the tools, did not expect %q:\n%s", unwanted, snapshot.CombinedPrompt)
		}
	}
	if block := snapshotBlockOfType(snapshot, builtInToolsInstructionBlockType); block == nil || !block.Enabled || block.EstimatedTokens <= 0 {
		t.Fatalf("enabled sub-agent tools block must carry its hints and estimate: %+v", block)
	}
}

func TestGoldenPromptWithoutProject(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	sess.ProjectID = nil
	snapshot := composeGoldenPrompt(t, server, store, sess, false, "read", "bash", "sql_query", "session_worktree_create")

	assertPromptOutline(t, snapshot.CombinedPrompt,
		globalSystemPromptBlockType,
		textInstructionBlockType,
		environmentContextBlockType,
	)
	if !strings.Contains(snapshot.CombinedPrompt, "No project root is associated with this session.") {
		t.Fatalf("expected the no-project notice:\n%s", snapshot.CombinedPrompt)
	}
}

func TestRouterRulesOnlyInSoulSessions(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	marker := promptOutlineMarkers[routerRulesBlockType]
	if prompt := composeGoldenPrompt(t, server, store, sess, false, "read", "bash").CombinedPrompt; strings.Contains(prompt, marker) {
		t.Fatalf("regular project sessions must not carry the router rules:\n%s", prompt)
	}

	soulID := storage.SystemProjectSoulID
	sess.ProjectID = &soulID
	if prompt := composeGoldenPrompt(t, server, store, sess, false, "read").CombinedPrompt; strings.Contains(prompt, marker) {
		t.Fatalf("router rules need a tool that can call the API:\n%s", prompt)
	}
	prompt := composeGoldenPrompt(t, server, store, sess, false, "read", "bash").CombinedPrompt
	assertPromptOutline(t, prompt,
		globalSystemPromptBlockType,
		textInstructionBlockType,
		routerRulesBlockType,
		environmentContextBlockType,
	)
}

func TestPromptSectionsRenderInLayerOrder(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	settings, _ := store.GetSettings()
	c, _ := server.newPromptCtx(sess, settings, nil, nil)

	last := promptLayerStatic
	for _, planned := range c.plan() {
		if planned.section.Layer < last {
			t.Fatalf("section %s of layer %d is planned after layer %d", planned.section.ID, planned.section.Layer, last)
		}
		last = planned.section.Layer
	}
	if last != promptLayerSession {
		t.Fatalf("session layer must close the prompt, got layer %d", last)
	}
}

func TestInstructionBlockRequiresTools(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	settings, _ := store.GetSettings()
	settings[agentInstructionBlocksSettingKey] = `[{"type":"text","value":"Prefer EXPLAIN before heavy queries.","requires_tools":["sql_query"]}]`

	with := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read", "sql_query"), false))
	if !strings.Contains(with.CombinedPrompt, "Prefer EXPLAIN before heavy queries.") {
		t.Fatalf("block must render when its tool is sent:\n%s", with.CombinedPrompt)
	}
	without := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read"), false))
	if strings.Contains(without.CombinedPrompt, "Prefer EXPLAIN before heavy queries.") {
		t.Fatalf("block must disappear with its tool:\n%s", without.CombinedPrompt)
	}
	if block := snapshotBlockOfType(without, textInstructionBlockType); block == nil || !block.Enabled || block.EstimatedTokens != 0 {
		t.Fatalf("skipped block must stay visible with no token cost: %+v", block)
	}
	draft := server.composeSystemPromptSnapshotForTools(sess, settings, nil)
	if !strings.Contains(draft.CombinedPrompt, "Prefer EXPLAIN before heavy queries.") {
		t.Fatalf("estimates without a tool set must show every block:\n%s", draft.CombinedPrompt)
	}
}

func TestUserBlockCannotImpersonateBuiltInSection(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	settings, _ := store.GetSettings()
	settings[agentInstructionBlocksSettingKey] = `[{"type":"environment_context","value":"Custom note."}]`

	snapshot := server.composeSystemPromptSnapshotForTools(sess, settings, newPromptToolSet(promptDefs("read"), false))
	if strings.Count(snapshot.CombinedPrompt, "Environment context:") != 1 || !strings.Contains(snapshot.CombinedPrompt, "(text):\nCustom note.") {
		t.Fatalf("unknown block types must render as plain text blocks:\n%s", snapshot.CombinedPrompt)
	}
}

func persistedPromptSnapshot(t *testing.T, store *storage.SQLiteStore, sessionID string) systemPromptSnapshot {
	t.Helper()
	raw, err := store.GetSystemPromptSnapshot(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot systemPromptSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestPreRunSnapshotIsADraftUntilToolsAreSent(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	draftPrompt, err := server.buildSystemPromptForSession(sess)
	if err != nil {
		t.Fatal(err)
	}
	waitHint := server.toolManagerForSession(sess).PromptHint("wait_until")
	if draft := persistedPromptSnapshot(t, store, sess.ID); draft.Frozen || waitHint == "" || !strings.Contains(draftPrompt, waitHint) {
		t.Fatalf("pre-run snapshot must be an unfrozen draft of every tool: frozen=%v", draft.Frozen)
	}

	prompt := server.systemPromptForTools(sess, promptDefs("read", "grep", tools.EnableToolsToolName))
	if strings.Contains(prompt, waitHint) || strings.Contains(prompt, enabledToolsDeltaHeader) {
		t.Fatalf("first send must compose for the selected tools instead of patching the draft:\n%s", prompt)
	}
	frozen := persistedPromptSnapshot(t, store, sess.ID)
	if !frozen.Frozen || strings.TrimSpace(frozen.CombinedPrompt) != prompt || frozen.ToolsEstimated <= 0 {
		t.Fatalf("sent prompt must be frozen with its tool schema estimate: %+v", frozen)
	}
	if again, err := server.buildSystemPromptForSession(sess); err != nil || again != prompt {
		t.Fatalf("later pre-run checks must reuse the frozen prompt: %v", err)
	}
}

func TestEnableToolsAppendsToFrozenPrefix(t *testing.T) {
	server, store, sess := goldenPromptTestServer(t)
	frozenPrompt := server.systemPromptForTools(sess, promptDefs("read", "grep", "man", tools.EnableToolsToolName))
	if strings.Contains(frozenPrompt, "Name: orders") || strings.Contains(frozenPrompt, "- reviewer - Reviewer") {
		t.Fatalf("narrow tool set must not describe hidden tools:\n%s", frozenPrompt)
	}

	expandedDefs := promptDefs("read", "grep", "man", "sql_query", "delegate_to_agent", "wait_for_agent")
	expanded := server.systemPromptForTools(sess, expandedDefs)
	if !strings.HasPrefix(expanded, frozenPrompt) || expanded == frozenPrompt {
		t.Fatalf("enable_tools must append to the frozen prefix\nfrozen:\n%s\n\nexpanded:\n%s", frozenPrompt, expanded)
	}
	appended := strings.TrimPrefix(expanded, frozenPrompt)
	waitHint := server.toolManagerForSession(sess).PromptHint("wait_for_agent")
	for _, want := range []string{enabledToolsDeltaHeader, waitHint, "Name: orders", "- reviewer - Reviewer"} {
		if want == "" || !strings.Contains(appended, want) {
			t.Fatalf("expected %q in the appended part:\n%s", want, appended)
		}
	}
	for _, unwanted := range []string{"- read", "- grep", "- sql_query", "Environment context:", "Answer briefly.", "`man`"} {
		if strings.Contains(appended, unwanted) {
			t.Fatalf("appended part must only describe what the new tools unlock, found %q:\n%s", unwanted, appended)
		}
	}
	if again := server.systemPromptForTools(sess, expandedDefs); again != expanded {
		t.Fatal("unchanged tool set must keep the prompt byte-identical")
	}
	persisted := persistedPromptSnapshot(t, store, sess.ID)
	if strings.TrimSpace(persisted.CombinedPrompt) != expanded || strings.Join(persisted.ToolNames, ",") != "delegate_to_agent,grep,man,read,sql_query,wait_for_agent" {
		t.Fatalf("persisted snapshot must follow the sent prompt and tools: %v", persisted.ToolNames)
	}
	if block := snapshotBlockOfType(&persisted, enabledToolsBlockType); block == nil || block.EstimatedTokens <= 0 {
		t.Fatalf("appended tools must be visible as their own block: %+v", persisted.Blocks)
	}

	shrunk := server.systemPromptForTools(sess, promptDefs("read", "grep"))
	if strings.Contains(shrunk, "Name: orders") || strings.Contains(shrunk, enabledToolsDeltaHeader) || strings.Contains(shrunk, "`man`") {
		t.Fatalf("removed tools must rebuild the prompt instead of leaving stale sections:\n%s", shrunk)
	}
}

func TestSystemPromptForToolsPreservesLegacySnapshot(t *testing.T) {
	server, _, sess := goldenPromptTestServer(t)
	legacy := "Environment context:\n- Current time: 2026-10-14T18:33:24+03:00 (Local)"
	attachSessionSystemPromptSnapshot(sess, &systemPromptSnapshot{BasePrompt: "Legacy", CombinedPrompt: legacy, ConfiguredAgentsVersion: 1})

	if got := server.systemPromptForTools(sess, promptDefs("read", "bash")); got != legacy {
		t.Fatalf("snapshot frozen before tool tracking must keep its cached prefix, got:\n%s", got)
	}
}

func TestIntegrationSkillsSectionCompactsDuplicatesAndDefaultMode(t *testing.T) {
	server, store, sess := readOnlyPromptTestServer(t)
	now := time.Now()
	for _, integration := range []*storage.Integration{
		{ID: "i-brave", Provider: "brave_search", Name: "Brave Search", Mode: "notify_only", Enabled: true, CreatedAt: now, UpdatedAt: now},
		{ID: "i-comfy", Provider: "comfyui", Name: "comfy ui", Mode: "notify_only", Enabled: true, CreatedAt: now, UpdatedAt: now},
		{ID: "i-a2", Provider: "a2_registry", Name: "A2 Registry", Mode: "duplex", Enabled: true, CreatedAt: now, UpdatedAt: now},
		{ID: "i-tg", Provider: "telegram", Name: "Telegram bot", Mode: "duplex", Enabled: true, CreatedAt: now, UpdatedAt: now},
		{ID: "i-tg-user", Provider: "telegram_user", Name: "Telegram reader", Mode: "notify_only", Enabled: true, CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.SaveIntegration(integration); err != nil {
			t.Fatal(err)
		}
	}

	section, errMsg := server.resolveIntegrationSkillsSection(sess, nil)
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	want := "Enabled integrations: a2_registry (duplex), brave_search, comfyui, Exa Search (exa/duplex), Work Jira (jira/duplex), Telegram bot (telegram/duplex), Telegram reader (telegram_user)"
	if section != want {
		t.Fatalf("integration skills section\n got: %q\nwant: %q", section, want)
	}
}
