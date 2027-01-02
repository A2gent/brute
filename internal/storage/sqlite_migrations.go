package storage

import (
	"database/sql"
	"fmt"
	"strings"
)

// Migrations stay isolated so schema changes remain easy to review without touching CRUD code.

// migrate runs database migrations
func (s *SQLiteStore) migrate() error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			agent_id TEXT NOT NULL,
			parent_id TEXT,
			project_id TEXT,
			title TEXT DEFAULT '',
			summary TEXT DEFAULT '',
			status TEXT NOT NULL,
			metadata TEXT,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT,
			tool_calls TEXT,
			tool_results TEXT,
			metadata TEXT,
			timestamp TIMESTAMP NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session_id ON messages(session_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_parent_id ON sessions(parent_id)`,
		// Migration to add title column if it doesn't exist
		`ALTER TABLE sessions ADD COLUMN title TEXT DEFAULT ''`,
		// Migration: concise one-sentence session label for dense lists.
		`ALTER TABLE sessions ADD COLUMN summary TEXT DEFAULT ''`,
		// Migration to add project_id column to sessions
		`ALTER TABLE sessions ADD COLUMN project_id TEXT`,
		// Migration to add metadata column to messages
		`ALTER TABLE messages ADD COLUMN metadata TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_project_id ON sessions(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_project_created ON sessions(project_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_created ON sessions(created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session_timestamp ON messages(session_id, timestamp)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_token_usage ON messages(` + tokenUsageProviderSQL + `, timestamp) WHERE ` + tokenUsageMessageSQL,
		`CREATE INDEX IF NOT EXISTS idx_messages_injected_user ON messages(session_id, timestamp) WHERE ` + injectedUserMessageSQL,
		// Recurring jobs table
		`CREATE TABLE IF NOT EXISTS recurring_jobs (
				id TEXT PRIMARY KEY,
				project_id TEXT,
				name TEXT NOT NULL,
				schedule_human TEXT NOT NULL,
				schedule_cron TEXT NOT NULL,
				task_prompt TEXT NOT NULL,
				task_prompt_source TEXT NOT NULL DEFAULT 'text',
				task_prompt_file TEXT NOT NULL DEFAULT '',
				llm_provider TEXT,
				enabled INTEGER NOT NULL DEFAULT 1,
				last_run_at TIMESTAMP,
				next_run_at TIMESTAMP,
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL
			)`,
		`ALTER TABLE recurring_jobs ADD COLUMN project_id TEXT`,
		`ALTER TABLE recurring_jobs ADD COLUMN task_prompt_source TEXT NOT NULL DEFAULT 'text'`,
		`ALTER TABLE recurring_jobs ADD COLUMN task_prompt_file TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN llm_provider TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_recurring_jobs_project_id ON recurring_jobs(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_recurring_jobs_next_run ON recurring_jobs(next_run_at)`,
		`CREATE INDEX IF NOT EXISTS idx_recurring_jobs_enabled ON recurring_jobs(enabled)`,
		// Job executions table
		`CREATE TABLE IF NOT EXISTS job_executions (
			id TEXT PRIMARY KEY,
			job_id TEXT NOT NULL,
			session_id TEXT,
			status TEXT NOT NULL,
			output TEXT,
			error TEXT,
			started_at TIMESTAMP NOT NULL,
			finished_at TIMESTAMP,
			FOREIGN KEY (job_id) REFERENCES recurring_jobs(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_job_executions_job_id ON job_executions(job_id)`,
		`CREATE INDEX IF NOT EXISTS idx_job_executions_started_at ON job_executions(started_at)`,
		// Migration: Add job_id column to sessions
		`ALTER TABLE sessions ADD COLUMN job_id TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_job_id ON sessions(job_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_active_project_created ON sessions(project_id, created_at DESC) WHERE ` + activeSessionSQL,
		// App settings key/value table for Brute-managed settings only. User
		// environment variables live in custom_env and are applied explicitly.
		`CREATE TABLE IF NOT EXISTS app_settings (
				key TEXT PRIMARY KEY,
				value TEXT NOT NULL,
				updated_at TIMESTAMP NOT NULL
			)`,
		`CREATE TABLE IF NOT EXISTS custom_env (
				key TEXT PRIMARY KEY,
				value TEXT NOT NULL,
				updated_at TIMESTAMP NOT NULL
			)`,
		// Channel integrations (Telegram/Slack/Discord/WhatsApp/Webhook)
		`CREATE TABLE IF NOT EXISTS integrations (
			id TEXT PRIMARY KEY,
			provider TEXT NOT NULL,
			name TEXT NOT NULL,
			mode TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			config TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_integrations_provider ON integrations(provider)`,
		// Leonardo async generations
		`CREATE TABLE IF NOT EXISTS leonardo_generations (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			tool_call_id TEXT NOT NULL,
			integration_id TEXT NOT NULL,
			generation_id TEXT NOT NULL UNIQUE,
			status TEXT NOT NULL,
			prompt TEXT NOT NULL DEFAULT '',
			request_json TEXT NOT NULL DEFAULT '',
			response_json TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
			FOREIGN KEY (integration_id) REFERENCES integrations(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_leonardo_generations_generation_id ON leonardo_generations(generation_id)`,
		`CREATE INDEX IF NOT EXISTS idx_leonardo_generations_session_id ON leonardo_generations(session_id)`,
		// MCP server registry
		`CREATE TABLE IF NOT EXISTS mcp_servers (
			id TEXT PRIMARY KEY,
			project_id TEXT,
			name TEXT NOT NULL,
			transport TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			config TEXT NOT NULL,
			last_test_at TIMESTAMP,
			last_test_success INTEGER,
			last_test_message TEXT,
			last_estimated_tokens INTEGER,
			last_tool_count INTEGER,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`ALTER TABLE mcp_servers ADD COLUMN project_id TEXT`,
		`ALTER TABLE mcp_servers ADD COLUMN last_test_at TIMESTAMP`,
		`ALTER TABLE mcp_servers ADD COLUMN last_test_success INTEGER`,
		`ALTER TABLE mcp_servers ADD COLUMN last_test_message TEXT`,
		`ALTER TABLE mcp_servers ADD COLUMN last_estimated_tokens INTEGER`,
		`ALTER TABLE mcp_servers ADD COLUMN last_tool_count INTEGER`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_servers_project_id ON mcp_servers(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_servers_transport ON mcp_servers(transport)`,
		// Projects for optional session grouping
		`CREATE TABLE IF NOT EXISTS projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			folders TEXT NOT NULL DEFAULT '[]',
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_projects_name ON projects(name)`,
		// Migration: Add is_system column to projects
		`ALTER TABLE projects ADD COLUMN is_system INTEGER NOT NULL DEFAULT 0`,
		// Migration: Change folders to folder (single folder, nullable)
		`ALTER TABLE projects ADD COLUMN folder TEXT`,
		// Project-scoped settings hold per-project prompt assembly options.
		`ALTER TABLE projects ADD COLUMN settings TEXT NOT NULL DEFAULT '{}'`,
		// Browser-extension project auto-detection patterns. Stored as JSON to keep
		// the project table compact and preserve the existing CRUD interface.
		`ALTER TABLE projects ADD COLUMN url_patterns TEXT NOT NULL DEFAULT '[]'`,
		// Migration: Add task_progress column to sessions
		`ALTER TABLE sessions ADD COLUMN task_progress TEXT`,
		// Session templates are reusable prompt snippets for pre-filling new sessions.
		`CREATE TABLE IF NOT EXISTS session_templates (
					id TEXT PRIMARY KEY,
					name TEXT NOT NULL,
					slash_command TEXT NOT NULL DEFAULT '',
					content TEXT NOT NULL,
					created_at TIMESTAMP NOT NULL,
					updated_at TIMESTAMP NOT NULL
				)`,
		`ALTER TABLE session_templates ADD COLUMN slash_command TEXT NOT NULL DEFAULT ''`,
		// Keep the legacy slash_command column, but templates now bind one portable agent ID.
		`ALTER TABLE session_templates ADD COLUMN agent_id TEXT NOT NULL DEFAULT ''`,
		`DROP INDEX IF EXISTS idx_session_templates_slash_command`,
		`CREATE INDEX IF NOT EXISTS idx_session_templates_name ON session_templates(name COLLATE NOCASE)`,
		// Messages the user queued while a run was active. Kept out of the
		// transcript/sessions row so a running agent's whole-session Save cannot
		// delete or overwrite them.
		`CREATE TABLE IF NOT EXISTS session_pending_messages (
				seq INTEGER PRIMARY KEY AUTOINCREMENT,
				id TEXT NOT NULL UNIQUE,
				session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
				content TEXT NOT NULL,
				images TEXT NOT NULL DEFAULT '',
				created_at TIMESTAMP NOT NULL
			)`,
		`CREATE INDEX IF NOT EXISTS idx_session_pending_messages_session ON session_pending_messages(session_id, seq)`,
		// Sub-agents table
		`CREATE TABLE IF NOT EXISTS sub_agents (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				project_id TEXT,
				provider TEXT NOT NULL DEFAULT '',
				model TEXT NOT NULL DEFAULT '',
				enabled_tools TEXT NOT NULL DEFAULT '[]',
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL
			)`,
		// Migration: add optional project binding and instruction blocks to sub_agents.
		`ALTER TABLE sub_agents ADD COLUMN instruction_blocks TEXT NOT NULL DEFAULT '[]'`,
		// Project Databases
		`CREATE TABLE IF NOT EXISTS project_databases (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			name TEXT NOT NULL,
			engine TEXT NOT NULL,
			dsn TEXT NOT NULL,
			environment TEXT NOT NULL,
			is_read_only INTEGER NOT NULL DEFAULT 1,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL,
			FOREIGN KEY(project_id) REFERENCES projects(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_project_databases_project_id ON project_databases(project_id)`,
		`ALTER TABLE sub_agents ADD COLUMN project_id TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_sub_agents_project_id ON sub_agents(project_id)`,
		`CREATE TABLE IF NOT EXISTS project_pr_descriptions (
			project_id TEXT NOT NULL,
			repo_path TEXT NOT NULL DEFAULT '',
			branch TEXT NOT NULL,
			base_branch TEXT NOT NULL,
			content TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL,
			PRIMARY KEY(project_id, repo_path, branch, base_branch),
			FOREIGN KEY(project_id) REFERENCES projects(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_project_pr_descriptions_project_id ON project_pr_descriptions(project_id)`,
		`CREATE TABLE IF NOT EXISTS project_test_cache (
			project_id TEXT NOT NULL,
			repo_path TEXT NOT NULL DEFAULT '',
			branch TEXT NOT NULL,
			base_branch TEXT NOT NULL DEFAULT '',
			scope_hash TEXT NOT NULL,
			test_response TEXT NOT NULL DEFAULT '',
			coverage_response TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL,
			PRIMARY KEY(project_id, repo_path, branch, base_branch, scope_hash),
			FOREIGN KEY(project_id) REFERENCES projects(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_project_test_cache_project_id ON project_test_cache(project_id)`,
		`CREATE TABLE IF NOT EXISTS project_git_review_overlay_cache (
				project_id TEXT NOT NULL,
				repo_path TEXT NOT NULL DEFAULT '',
				branch TEXT NOT NULL,
				base_branch TEXT NOT NULL DEFAULT '',
				file_path TEXT NOT NULL,
				diff_hash TEXT NOT NULL,
				annotations_json TEXT NOT NULL DEFAULT '[]',
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL,
				PRIMARY KEY(project_id, repo_path, branch, base_branch, file_path),
				FOREIGN KEY(project_id) REFERENCES projects(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS idx_project_git_review_overlay_cache_project_id ON project_git_review_overlay_cache(project_id)`,
		// Stored unified agent definitions (docker/remote runtime installations).
		`CREATE TABLE IF NOT EXISTS agent_definitions (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				runtime TEXT NOT NULL,
				project_id TEXT,
				definition_yaml TEXT NOT NULL,
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL
			)`,
		`ALTER TABLE agent_definitions ADD COLUMN project_id TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_agent_definitions_runtime ON agent_definitions(runtime)`,
		`CREATE INDEX IF NOT EXISTS idx_agent_definitions_project_id ON agent_definitions(project_id)`,
		`ALTER TABLE recurring_jobs ADD COLUMN run_target TEXT NOT NULL DEFAULT 'workflow'`,
		`ALTER TABLE recurring_jobs ADD COLUMN workflow_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN workflow_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN workflow_definition TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN launch_agent_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN launch_agent_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN launch_agent_runtime TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN unified_agent_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN docker_agent_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN llm_model TEXT NOT NULL DEFAULT ''`,
		// Existing loops default to serial queueing so concurrent runs stop colliding in one project.
		`ALTER TABLE recurring_jobs ADD COLUMN queue_serial INTEGER NOT NULL DEFAULT 1`,
		`ALTER TABLE recurring_jobs ADD COLUMN gate_tool TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN gate_params TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN gate_question TEXT NOT NULL DEFAULT ''`,
		// Event-triggered loops (hooks) reuse the loop run config but fire on inbound webhooks.
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_type TEXT NOT NULL DEFAULT 'schedule'`,
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_source TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_events TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_branches TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_condition TEXT NOT NULL DEFAULT ''`,
		// Repository a hook watches. Empty means events from any repository are accepted.
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_repository TEXT NOT NULL DEFAULT ''`,
		// Agent and loop whose sessions a local session hook watches. Empty means any.
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_agent_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_job_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN webhook_endpoint_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN webhook_url TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN webhook_signing_secret TEXT NOT NULL DEFAULT ''`,
		// Named queue (pipeline) a loop's sessions wait in; empty means the project default queue.
		`ALTER TABLE recurring_jobs ADD COLUMN queue_name TEXT NOT NULL DEFAULT ''`,
		// Set while a loop waits for its provider quota to reset instead of failing on each tick.
		`ALTER TABLE recurring_jobs ADD COLUMN quota_wait_until TIMESTAMP NULL`,
		`ALTER TABLE recurring_jobs ADD COLUMN quota_wait_provider TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE recurring_jobs ADD COLUMN ignore_resource_limits INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE recurring_jobs ADD COLUMN trigger_repeat_delay INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE recurring_jobs ADD COLUMN position INTEGER NOT NULL DEFAULT 0`,
		// Tasks are first-class project records. A foreign key enforces the product decision
		// that every task belongs to exactly one existing project.
		`CREATE TABLE IF NOT EXISTS tasks (
				id TEXT PRIMARY KEY,
				project_id TEXT NOT NULL,
				ref TEXT NOT NULL,
				seq INTEGER NOT NULL,
				title TEXT NOT NULL,
				body TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'todo',
				priority INTEGER NOT NULL DEFAULT 2,
				complexity INTEGER NOT NULL DEFAULT 0,
				tags TEXT NOT NULL DEFAULT '[]',
				price TEXT NOT NULL DEFAULT '',
				position REAL NOT NULL DEFAULT 0,
				created_by TEXT NOT NULL DEFAULT 'user',
				source_key TEXT NOT NULL DEFAULT '',
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL,
				started_at TIMESTAMP,
				completed_at TIMESTAMP,
				FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE
			)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_project_ref ON tasks(project_id, ref)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_project_source ON tasks(project_id, source_key) WHERE source_key <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project_id, status)`,
		`ALTER TABLE tasks ADD COLUMN image TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN hours INTEGER NOT NULL DEFAULT 0`,
		// Project-scoped integrations: "" keeps an integration global.
		`ALTER TABLE integrations ADD COLUMN project_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sub_agents ADD COLUMN project_integrations_only INTEGER NOT NULL DEFAULT 0`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_session ON tasks(session_id) WHERE session_id <> ''`,
		`CREATE TABLE IF NOT EXISTS task_dependencies (
				task_id TEXT NOT NULL,
				depends_on_task_id TEXT NOT NULL,
				project_id TEXT NOT NULL,
				PRIMARY KEY (task_id, depends_on_task_id),
				CHECK (task_id <> depends_on_task_id),
				FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE CASCADE,
				FOREIGN KEY (depends_on_task_id) REFERENCES tasks(id) ON DELETE CASCADE,
				FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE
			)`,
		`CREATE INDEX IF NOT EXISTS idx_task_dependencies_prerequisite ON task_dependencies(depends_on_task_id)`,
		// Records one-time built-in seeds so user deletions are not undone on restart.
		`CREATE TABLE IF NOT EXISTS builtin_seeds (
				id TEXT PRIMARY KEY,
				seeded_at TIMESTAMP NOT NULL
			)`,
		// A table instead of session metadata so slot allocation is one atomic INSERT.
		`CREATE TABLE IF NOT EXISTS session_worktrees (
				session_id TEXT PRIMARY KEY,
				project_id TEXT NOT NULL,
				path TEXT NOT NULL,
				branch TEXT NOT NULL,
				base_ref TEXT NOT NULL,
				slot INTEGER NOT NULL,
				created_at TIMESTAMP NOT NULL,
				FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
				FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE
			)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_session_worktrees_project_slot ON session_worktrees(project_id, slot)`,
		`CREATE TABLE IF NOT EXISTS session_worktree_joins (
				session_id TEXT PRIMARY KEY,
				owner_session_id TEXT NOT NULL,
				FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
				FOREIGN KEY (owner_session_id) REFERENCES session_worktrees(session_id) ON DELETE CASCADE
			)`,
		`DROP TABLE IF EXISTS team_messages`,
		`DROP TABLE IF EXISTS team_run_members`,
		`DROP TABLE IF EXISTS team_runs`,
		`DROP TABLE IF EXISTS teams`,
		`ALTER TABLE project_databases ADD COLUMN schema TEXT NOT NULL DEFAULT ''`,
	}

	for _, m := range migrations {
		shouldRun, err := s.shouldRunMigration(m)
		if err != nil {
			return fmt.Errorf("failed to inspect migration target: %w", err)
		}
		if !shouldRun {
			continue
		}
		// Ignore only duplicate-column ALTER errors so lock and syntax failures
		// still stop startup instead of leaving a partially migrated schema.
		_, err = s.db.Exec(m)
		if err != nil && !(strings.HasPrefix(m, "ALTER") && isSQLiteDuplicateColumnError(err)) {
			return fmt.Errorf("migration failed: %w", err)
		}
	}
	if err := s.migrateSessionDisplayMetadata(); err != nil {
		return fmt.Errorf("failed to migrate session display metadata: %w", err)
	}
	if err := s.migrateSessionCompressionEntries(); err != nil {
		return fmt.Errorf("failed to migrate compression entries: %w", err)
	}
	if err := s.migrateSessionSystemPromptSnapshots(); err != nil {
		return fmt.Errorf("failed to migrate system prompt snapshots: %w", err)
	}
	if err := s.migrateCompactSessionMetadata(); err != nil {
		return fmt.Errorf("failed to compact session metadata: %w", err)
	}
	if err := s.migrateBrokenTaskRefs(); err != nil {
		return fmt.Errorf("failed to migrate broken task refs: %w", err)
	}
	if err := s.migrateLegacyCustomEnvFromAppSettings(); err != nil {
		return fmt.Errorf("failed to migrate custom env settings: %w", err)
	}
	if err := s.migrateBrowserChromeHeadlessSetting(); err != nil {
		return fmt.Errorf("failed to migrate browser Chrome headless setting: %w", err)
	}
	// Move legacy global project prompt options into project rows once the
	// settings column exists. Branch task documentation settings are project
	// scoped, so their old global env-style keys are removed after migration.
	if err := s.migrateProjectPromptSettingsFromAppSettings(); err != nil {
		return fmt.Errorf("failed to migrate project prompt settings: %w", err)
	}

	// Seed system projects (idempotent - uses INSERT OR IGNORE)
	if err := s.seedSystemProjects(); err != nil {
		return fmt.Errorf("failed to seed system projects: %w", err)
	}
	if err := s.seedBuiltInSubAgents(); err != nil {
		return fmt.Errorf("failed to seed built-in sub-agents: %w", err)
	}
	if err := s.seedBuiltInRecurringJobs(); err != nil {
		return fmt.Errorf("failed to seed built-in recurring jobs: %w", err)
	}

	return nil
}

func (s *SQLiteStore) shouldRunMigration(statement string) (bool, error) {
	normalized := strings.TrimSpace(statement)
	fields := strings.Fields(normalized)
	if len(fields) == 0 {
		return false, nil
	}

	if len(fields) >= 6 &&
		strings.EqualFold(fields[0], "ALTER") &&
		strings.EqualFold(fields[1], "TABLE") &&
		strings.EqualFold(fields[3], "ADD") &&
		strings.EqualFold(fields[4], "COLUMN") {
		exists, err := s.columnExists(cleanSQLiteIdentifier(fields[2]), cleanSQLiteIdentifier(fields[5]))
		return !exists, err
	}

	if len(fields) >= 6 &&
		strings.EqualFold(fields[0], "CREATE") &&
		strings.EqualFold(fields[1], "TABLE") &&
		strings.EqualFold(fields[2], "IF") &&
		strings.EqualFold(fields[3], "NOT") &&
		strings.EqualFold(fields[4], "EXISTS") {
		exists, err := s.tableExists(cleanSQLiteIdentifier(fields[5]))
		return !exists, err
	}

	indexNamePos := -1
	if len(fields) >= 6 &&
		strings.EqualFold(fields[0], "CREATE") &&
		strings.EqualFold(fields[1], "INDEX") &&
		strings.EqualFold(fields[2], "IF") &&
		strings.EqualFold(fields[3], "NOT") &&
		strings.EqualFold(fields[4], "EXISTS") {
		indexNamePos = 5
	}
	if len(fields) >= 7 &&
		strings.EqualFold(fields[0], "CREATE") &&
		strings.EqualFold(fields[1], "UNIQUE") &&
		strings.EqualFold(fields[2], "INDEX") &&
		strings.EqualFold(fields[3], "IF") &&
		strings.EqualFold(fields[4], "NOT") &&
		strings.EqualFold(fields[5], "EXISTS") {
		indexNamePos = 6
	}
	if indexNamePos >= 0 {
		exists, err := s.indexExists(cleanSQLiteIdentifier(fields[indexNamePos]))
		return !exists, err
	}

	return true, nil
}

func (s *SQLiteStore) tableExists(name string) (bool, error) {
	return s.sqliteMasterObjectExists("table", name)
}

func (s *SQLiteStore) indexExists(name string) (bool, error) {
	return s.sqliteMasterObjectExists("index", name)
}

func (s *SQLiteStore) sqliteMasterObjectExists(objectType, name string) (bool, error) {
	if strings.TrimSpace(name) == "" {
		return false, nil
	}
	var found int
	err := s.db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = ? AND name = ? LIMIT 1`, objectType, name).Scan(&found)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *SQLiteStore) columnExists(tableName, columnName string) (bool, error) {
	if strings.TrimSpace(tableName) == "" || strings.TrimSpace(columnName) == "" {
		return false, nil
	}
	rows, err := s.db.Query("PRAGMA table_info(" + quoteSQLiteIdentifier(tableName) + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name string
		var columnType string
		var notNull int
		var defaultValue sql.NullString
		var primaryKey int
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, err
		}
		if strings.EqualFold(name, columnName) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, nil
}

func cleanSQLiteIdentifier(identifier string) string {
	cleaned := strings.TrimSpace(identifier)
	cleaned = strings.TrimSuffix(cleaned, "(")
	cleaned = strings.Trim(cleaned, "`\"[]")
	if idx := strings.Index(cleaned, "("); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	return strings.TrimSpace(cleaned)
}

func quoteSQLiteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}

func (s *SQLiteStore) migrateLegacyCustomEnvFromAppSettings() error {
	rows, err := s.db.Query(`SELECT key, value, updated_at FROM app_settings`)
	if err != nil {
		return err
	}
	type settingRow struct {
		key       string
		value     string
		updatedAt string
	}
	legacyCustom := []settingRow{}
	managedKeys := []string{}
	for rows.Next() {
		var row settingRow
		if err := rows.Scan(&row.key, &row.value, &row.updatedAt); err != nil {
			rows.Close()
			return err
		}
		if isManagedAppSettingKey(row.key) {
			managedKeys = append(managedKeys, strings.TrimSpace(row.key))
			continue
		}
		legacyCustom = append(legacyCustom, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, row := range legacyCustom {
		key := strings.TrimSpace(row.key)
		if key == "" {
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO custom_env (key, value, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
		`, key, row.value, row.updatedAt); err != nil {
			return fmt.Errorf("failed to migrate legacy custom env %q: %w", key, err)
		}
		if _, err := tx.Exec(`DELETE FROM app_settings WHERE key = ?`, row.key); err != nil {
			return fmt.Errorf("failed to remove legacy custom env %q from app_settings: %w", key, err)
		}
	}

	// Remove duplicate blank/trim-variant rows from app_settings; SaveSettings
	// will continue writing canonical keys only.
	for _, key := range managedKeys {
		if strings.TrimSpace(key) == "" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM app_settings WHERE TRIM(key) = ? AND key <> ?`, key, key); err != nil {
			return fmt.Errorf("failed to normalize managed setting %q: %w", key, err)
		}
	}
	return tx.Commit()
}

func (s *SQLiteStore) migrateBrowserChromeHeadlessSetting() error {
	var value string
	var updatedAt interface{}
	err := s.db.QueryRow(`
		SELECT value, updated_at
		FROM custom_env
		WHERE key = ?
	`, BrowserChromeHeadlessSettingKey).Scan(&value, &updatedAt)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Preserve an already-saved managed value if both legacy and current rows exist.
	if _, err := tx.Exec(`
		INSERT INTO app_settings (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO NOTHING
	`, BrowserChromeHeadlessSettingKey, value, updatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM custom_env WHERE key = ?`, BrowserChromeHeadlessSettingKey); err != nil {
		return err
	}
	return tx.Commit()
}

func isSQLiteDuplicateColumnError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column name")
}

// Add and backfill atomically, and never request a write lock on later startups.
func (s *SQLiteStore) migrateSessionDisplayMetadata() error {
	exists, err := s.columnExists("sessions", "display_metadata")
	if err != nil || exists {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("ALTER TABLE sessions ADD COLUMN display_metadata TEXT"); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE sessions SET display_metadata = CASE WHEN json_valid(metadata) THEN json_remove(metadata, '$.context_compression_store') ELSE metadata END`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.checkpointMigrationWAL()
}
