// system_prompt.go keeps high-level system-prompt snapshot composition separate from HTTP handlers.
package http

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

const sessionSystemPromptSnapshotMetadataKey = storage.SystemPromptSnapshotMetadataKey

type systemPromptSnapshot struct {
	ConfiguredAgentsVersion int                         `json:"configured_agents_version,omitempty"`
	BasePrompt              string                      `json:"base_prompt"`
	CombinedPrompt          string                      `json:"combined_prompt"`
	BaseEstimated           int                         `json:"base_estimated_tokens"`
	CombinedEstimated       int                         `json:"combined_estimated_tokens"`
	Blocks                  []systemPromptBlockSnapshot `json:"blocks"`
	ToolNames               []string                    `json:"tool_names"`
	ToolsEstimated          int                         `json:"tools_estimated_tokens,omitempty"`
	ReadOnly                bool                        `json:"read_only,omitempty"`
	Frozen                  bool                        `json:"frozen,omitempty"`
}

type systemPromptBlockSnapshot struct {
	Type            string `json:"type"`
	Value           string `json:"value"`
	Enabled         bool   `json:"enabled"`
	ResolvedContent string `json:"resolved_content,omitempty"`
	SourcePath      string `json:"source_path,omitempty"`
	Error           string `json:"error,omitempty"`
	EstimatedTokens int    `json:"estimated_tokens"`
}

func (s *Server) buildSystemPromptForSession(sess *session.Session) (string, error) {
	snapshot, err := s.ensureSystemPromptSnapshot(sess)
	if err != nil {
		return "", err
	}
	if snapshot == nil {
		return "", nil
	}
	return strings.TrimSpace(snapshot.CombinedPrompt), nil
}

func (s *Server) ensureSessionSystemPromptSnapshot(sess *session.Session) *systemPromptSnapshot {
	snapshot, err := s.ensureSystemPromptSnapshot(sess)
	if err != nil {
		logging.Warn("Failed to prepare system prompt snapshot: %v", err)
	}
	return snapshot
}

// Detail responses retain the legacy metadata and top-level snapshot payloads,
// but persisting a snapshot must never rewrite a partial/display session.
func (s *Server) ensureDisplaySystemPromptSnapshot(sess *session.Session) (*systemPromptSnapshot, error) {
	return s.ensureSystemPromptSnapshot(sess)
}

func (s *Server) ensureSystemPromptSnapshot(sess *session.Session) (*systemPromptSnapshot, error) {
	return s.ensureSystemPromptSnapshotForTools(sess, nil, false)
}

func (s *Server) freezeSystemPromptSnapshot(sess *session.Session, toolSet *promptToolSet) (*systemPromptSnapshot, error) {
	return s.ensureSystemPromptSnapshotForTools(sess, toolSet, true)
}

func (s *Server) loadStoredSystemPromptSnapshot(sess *session.Session) error {
	if sessionSystemPromptSnapshot(sess) != nil {
		return nil
	}
	snapshots, ok := s.store.(storage.SystemPromptSnapshotStore)
	if !ok {
		return nil
	}
	raw, err := snapshots.GetSystemPromptSnapshot(sess.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		// A failed read is not evidence that a frozen prefix is missing.
		return fmt.Errorf("load system prompt snapshot for session %s: %w", sess.ID, err)
	}
	var snapshot systemPromptSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return fmt.Errorf("decode system prompt snapshot for session %s: %w", sess.ID, err)
	}
	attachSessionSystemPromptSnapshot(sess, &snapshot)
	return nil
}

func (s *Server) saveSystemPromptSnapshot(sess *session.Session, snapshot *systemPromptSnapshot) error {
	if snapshots, ok := s.store.(storage.SystemPromptSnapshotStore); ok {
		raw, err := json.Marshal(snapshot)
		if err == nil {
			err = snapshots.SaveSystemPromptSnapshot(sess.ID, raw)
		}
		if err != nil {
			return fmt.Errorf("persist system prompt snapshot for session %s: %w", sess.ID, err)
		}
	}
	attachSessionSystemPromptSnapshot(sess, snapshot)
	return nil
}

func (s *Server) sessionPromptSubAgent(sess *session.Session) *storage.SubAgent {
	if sess.Metadata == nil {
		return nil
	}
	rawSubAgentID, _ := sess.Metadata["sub_agent_id"].(string)
	subAgentID := strings.TrimSpace(rawSubAgentID)
	if subAgentID == "" {
		return nil
	}
	subAgent, err := s.store.GetSubAgent(subAgentID)
	if err != nil {
		logging.Warn("Failed to load sub-agent %s for session %s system prompt composition: %v", subAgentID, sess.ID, err)
		return nil
	}
	return subAgent
}

// Preserve existing snapshots, including legacy time labels: migrating them
// mid-session would itself invalidate the provider's cached prefix.
func (s *Server) systemPromptSnapshotStillCurrent(sess *session.Session, snapshot *systemPromptSnapshot, subAgent *storage.SubAgent) bool {
	if snapshot == nil || !snapshotHasEnvironmentContext(snapshot) {
		return false
	}
	if subAgent != nil {
		identity := fmt.Sprintf(`You are a sub-agent named "%s".`, strings.TrimSpace(subAgent.Name))
		return strings.Contains(snapshot.BasePrompt, identity) || strings.Contains(snapshot.CombinedPrompt, identity)
	}
	if snapshotHasOutdatedConfiguredAgentsBlock(snapshot) {
		return false
	}
	if snapshot.ConfiguredAgentsVersion == 0 && snapshotHasEnvironmentContextBlock(snapshot) {
		// Old snapshots omitted the entire catalog when nothing was running.
		// Migrate once if agents are now configured, without changing unrelated
		// legacy prefixes or rebuilding current empty catalogs every turn.
		entries, err := s.configuredDelegationAgents(sessionProjectIDForPrompt(sess))
		return err != nil || len(entries) == 0
	}
	return true
}

// A nil toolSet asks for whatever exists (display, pre-run checks) and only
// drafts a snapshot. freeze marks the tool set as sent to the model: from then
// on the prefix is kept byte-identical and newly enabled tools are appended.
func (s *Server) ensureSystemPromptSnapshotForTools(sess *session.Session, toolSet *promptToolSet, freeze bool) (*systemPromptSnapshot, error) {
	if sess == nil {
		return nil, nil
	}
	if err := s.loadStoredSystemPromptSnapshot(sess); err != nil {
		return nil, err
	}
	subAgent := s.sessionPromptSubAgent(sess)
	settings, err := s.store.GetSettings()
	if err != nil {
		logging.Warn("Failed to load settings for system prompt composition: %v", err)
		settings = map[string]string{}
	}

	if existing := sessionSystemPromptSnapshot(sess); s.systemPromptSnapshotStillCurrent(sess, existing, subAgent) {
		if toolSet == nil || existing.ToolNames == nil {
			return existing, nil
		}
		if existing.matchesTools(toolSet) {
			if existing.Frozen || !freeze {
				return existing, nil
			}
			existing.Frozen = true
			toolSet.stamp(existing)
			return existing, s.saveSystemPromptSnapshot(sess, existing)
		}
		if added, ok := toolSet.expansionOf(existing); ok && freeze {
			c, _ := s.newPromptCtx(sess, settings, subAgent, toolSet)
			expanded := c.appendToolDelta(existing, added)
			toolSet.stamp(expanded)
			return expanded, s.saveSystemPromptSnapshot(sess, expanded)
		}
	}

	if toolSet == nil {
		toolSet = s.sessionPromptToolSet(sess)
	}
	var snapshot *systemPromptSnapshot
	if subAgent != nil {
		snapshot = s.composeSubAgentSystemPromptSnapshotForTools(subAgent, sess, toolSet)
	} else {
		snapshot = s.composeSystemPromptSnapshotForTools(sess, settings, toolSet)
	}
	if snapshot == nil {
		return nil, nil
	}
	toolSet.stamp(snapshot)
	snapshot.Frozen = freeze
	if subAgent == nil {
		snapshot.ConfiguredAgentsVersion = 1
	}
	if err := s.saveSystemPromptSnapshot(sess, snapshot); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func sessionSystemPromptSnapshot(sess *session.Session) *systemPromptSnapshot {
	if sess == nil || sess.Metadata == nil {
		return nil
	}
	raw, ok := sess.Metadata[sessionSystemPromptSnapshotMetadataKey]
	if !ok {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var snapshot systemPromptSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil
	}
	snapshot.CombinedPrompt = strings.TrimSpace(snapshot.CombinedPrompt)
	snapshot.BasePrompt = strings.TrimSpace(snapshot.BasePrompt)
	if snapshot.CombinedPrompt == "" {
		return nil
	}
	return &snapshot
}

func attachSessionSystemPromptSnapshot(sess *session.Session, snapshot *systemPromptSnapshot) {
	if sess == nil || snapshot == nil {
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = make(map[string]interface{})
	}
	sess.Metadata[sessionSystemPromptSnapshotMetadataKey] = snapshot
}

func (s *Server) composeSystemPromptSnapshot(sess *session.Session) *systemPromptSnapshot {
	settings, err := s.store.GetSettings()
	if err != nil {
		logging.Warn("Failed to load settings for system prompt composition: %v", err)
		settings = map[string]string{}
	}
	return s.composeSystemPromptSnapshotWithSettings(sess, settings)
}

func (s *Server) promptProject(sess *session.Session) (id string, name string, root string) {
	if sess == nil || sess.ProjectID == nil || s.store == nil {
		return "", "", ""
	}
	id = strings.TrimSpace(*sess.ProjectID)
	if id == "" {
		return "", "", ""
	}
	project, err := s.store.GetProject(id)
	if err != nil || project == nil {
		return id, "", ""
	}
	if project.Folder != nil {
		root = absoluteCleanPath(strings.TrimSpace(*project.Folder), absoluteCleanPath(strings.TrimSpace(s.config.WorkDir), "."))
	}
	return id, strings.TrimSpace(project.Name), root
}

func (s *Server) resolveEnvironmentContextSection(sess *session.Session) (string, int) {
	workDir := absoluteCleanPath(strings.TrimSpace(s.config.WorkDir), ".")
	projectID, projectName, projectRoot := s.promptProject(sess)

	var sb strings.Builder
	sb.WriteString("Environment context:\n")
	sb.WriteString(fmt.Sprintf("- Operating system: %s/%s\n", runtime.GOOS, runtime.GOARCH))
	// Keep the cached system prefix stable, including when its snapshot is rebuilt.
	// UTC also avoids changing bytes when the server's local timezone changes.
	if sess != nil && !sess.CreatedAt.IsZero() {
		sb.WriteString(fmt.Sprintf("- Session created at: %s\n", sess.CreatedAt.UTC().Format(time.RFC3339)))
	}
	if workDir != "" {
		sb.WriteString(fmt.Sprintf("- Server working directory: %s\n", workDir))
	}
	if projectID != "" {
		sb.WriteString(fmt.Sprintf("- Project ID: %s\n", projectID))
	}
	if projectName != "" {
		sb.WriteString(fmt.Sprintf("- Project name: %s\n", projectName))
	}
	if projectRoot != "" {
		sb.WriteString(fmt.Sprintf("- Project root: %s\n", projectRoot))
		sb.WriteString("\nWhen working on files for this session, operate within the project root above unless the user explicitly asks for a different location. The project root may contain multiple components; inspect it before concluding a requested app or package is unavailable.")
	} else {
		sb.WriteString("\nNo project root is associated with this session. Use the server working directory as the default file scope.")
	}
	content := strings.TrimSpace(sb.String())
	return content, estimateTokensApprox(content)
}

func (s *Server) promptSessionWorktree(sess *session.Session) *storage.SessionWorktree {
	if _, _, projectRoot := s.promptProject(sess); projectRoot == "" {
		return nil
	}
	return s.sessionWorktree(sess)
}

// The branch is named before the task is known, so the agent may rename it; brute reads it back from git.
func (s *Server) resolveWorktreeSection(sess *session.Session) string {
	wt := s.promptSessionWorktree(sess)
	if wt == nil {
		return ""
	}
	return fmt.Sprintf("This session works in its own git worktree at %s (your working directory). Once the task is clear, you may rename its branch with `git branch -m <name>` following the project's branch naming conventions. Never move or rename the worktree folder: the session and the project's dev environment are bound to it. Delivery means integrating the verified commit into the local checkout at the project root (the branch open there), not merely pushing to origin/main. The Complete action saves changes, merges into the branch open in the project root (or the parent worktree) without pushing, then removes the worktree and archives the session. If local integration is blocked by uncommitted work or conflicts, preserve the worktree and report the blocker; do not claim delivery or remove it manually.", wt.Path)
}

// Without write tools the delivery rules are noise, but reads must still target the worktree.
func (s *Server) resolveWorktreeLocationSection(sess *session.Session) string {
	wt := s.promptSessionWorktree(sess)
	if wt == nil {
		return ""
	}
	return fmt.Sprintf("This session works in its own git worktree at %s (your working directory). Read files from it instead of the project root.", wt.Path)
}

func (s *Server) resolveWorktreeOnDemandSection(sess *session.Session) string {
	if _, _, projectRoot := s.promptProject(sess); projectRoot == "" {
		return ""
	}
	if s.sessionWorktree(sess) != nil || !s.sessionWorktreeOnDemand(sess) {
		return ""
	}
	return "This session gets its own git worktree on demand. Reading and exploring the project root is fine, but before you add, change or delete any file, or run any command that modifies code or git state, call the `session_worktree_create` tool once: it creates the worktree and returns its path. From then on work only inside that worktree (absolute paths under it, shell commands run from it) and never edit the project root folder. Once the task is clear, you may rename the worktree branch with `git branch -m <name>` following the project's branch naming conventions. Never move or rename the worktree folder. Delivery means integrating the verified commit into the local checkout at the project root (the branch open there), not merely pushing to origin/main. The Complete action saves changes, merges into the branch open in the project root without pushing, then removes the worktree and archives the session. If local integration is blocked by uncommitted work or conflicts, preserve the worktree and report the blocker; do not claim delivery or remove it manually."
}

// Lets the user ask any agent to retune the automatic router. Points at the API, not
// only the file: the server keeps config in memory and its next save would undo direct edits.
func (s *Server) resolveRouterRulesSection() string {
	router, ok := s.config.Providers[string(config.ProviderAutoRouter)]
	if !ok || router.RouterProvider == "" {
		return ""
	}
	api := fmt.Sprintf("http://127.0.0.1:%d/providers", s.Port())
	return fmt.Sprintf("Automatic router rules are stored in %s under providers.automatic_router.router_rules as [{match, provider, model, reasoning_effort}]; the router model picks the rule whose plain-text `match` best fits the request (the first rule is the default). `provider` may be a fallback-chain ref, which then must omit `model`. To change them, read the current list with GET %s, then PUT %s/automatic_router with {\"router_rules\": [...]} (the full list; it replaces the old one and is validated and saved). Do not edit the file directly: the running server would overwrite it.", config.GetConfigPath(), api, api)
}

// sql_query looks up connection_name in this list.
// DSN stays out: it can hold a password, and the agent only needs the name to connect.
func (s *Server) resolveProjectDatabasesSection(sess *session.Session) string {
	projectID := sessionProjectIDForPrompt(sess)
	if projectID == "" || s.store == nil {
		return ""
	}
	dbs, err := s.store.ListProjectDatabases(projectID)
	if err != nil || len(dbs) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Configured Project Databases:\n")
	for _, db := range dbs {
		ro := ""
		if db.IsReadOnly {
			ro = " (Read-only)"
		}
		sb.WriteString(fmt.Sprintf("- Name: %s | Environment: %s | Engine: %s%s\n", db.Name, db.Environment, db.Engine, ro))
	}
	return strings.TrimSpace(sb.String())
}

func (s *Server) composeSystemPromptSnapshotWithSettings(sess *session.Session, settings map[string]string) *systemPromptSnapshot {
	return s.composeSystemPromptSnapshotForTools(sess, settings, s.sessionPromptToolSet(sess))
}

func (s *Server) composeSystemPromptSnapshotForTools(sess *session.Session, settings map[string]string, toolSet *promptToolSet) *systemPromptSnapshot {
	c, basePrompt := s.newPromptCtx(sess, settings, nil, toolSet)
	if basePrompt == "" {
		return nil
	}
	return c.compose(basePrompt)
}

func snapshotHasOutdatedConfiguredAgentsBlock(snapshot *systemPromptSnapshot) bool {
	if snapshot == nil {
		return false
	}
	for _, block := range snapshot.Blocks {
		if strings.TrimSpace(block.Type) == "sub_agents" && configuredAgentsPromptBlockNeedsRefresh(block.ResolvedContent) {
			return true
		}
	}
	return configuredAgentsPromptBlockNeedsRefresh(snapshot.CombinedPrompt)
}

func configuredAgentsPromptBlockNeedsRefresh(content string) bool {
	return strings.Contains(content, legacyConfiguredAgentsPromptHeader) ||
		strings.Contains(content, legacySavedConfiguredAgentsPromptHeader) ||
		strings.Contains(content, runningConfiguredAgentsPromptHeader) ||
		strings.Contains(content, legacyRunningAgentsPromptHeader)
}

func snapshotHasEnvironmentContext(snapshot *systemPromptSnapshot) bool {
	if snapshot == nil {
		return false
	}
	for _, block := range snapshot.Blocks {
		if strings.TrimSpace(block.Type) == "environment_context" {
			return true
		}
	}
	return strings.Contains(snapshot.CombinedPrompt, "Environment context:")
}

func resolveMainAgentBasePrompt(settings map[string]string) string {
	if settings != nil {
		if configured := strings.TrimSpace(settings[agentBaseSystemPromptSettingKey]); configured != "" {
			return configured
		}
	}
	if configured := strings.TrimSpace(os.Getenv("AAGENT_SYSTEM_PROMPT")); configured != "" {
		return configured
	}
	if configured := strings.TrimSpace(os.Getenv(agentBaseSystemPromptSettingKey)); configured != "" {
		return configured
	}
	return agent.DefaultSystemPromptWithoutBuiltInTools()
}

// Custom/legacy prefixes can mention environment context as plain text. Only
// standard composed snapshots carry this block and need empty-catalog migration.
func snapshotHasEnvironmentContextBlock(snapshot *systemPromptSnapshot) bool {
	for _, block := range snapshot.Blocks {
		if strings.TrimSpace(block.Type) == "environment_context" {
			return true
		}
	}
	return false
}
