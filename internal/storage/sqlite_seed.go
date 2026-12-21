package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Seed helpers keep built-in records and Soul defaults together because migrations call them as one bootstrap step.

// System project IDs - must match frontend constants in Sidebar.tsx
const (
	SystemProjectAgentID = "system-agent"
	SystemProjectSoulID  = "system-soul"
)

const BuiltInSpecificationSubAgentID = "builtin-specification-agent"

const agentDefinitionSchemaRelPath = "agent-definitions/agent-definition.schema.yaml"

const agentDefinitionSchemaManagedMarker = "# A2gent managed agent definition schema"

const agentDefinitionSchemaYAML = agentDefinitionSchemaManagedMarker + `
$schema: "https://json-schema.org/draft/2020-12/schema"
$id: "https://a2gent.local/schemas/agent-definition.v1.schema.json"
title: A2gent Agent Definition
description: Unified reusable agent definition. Local reusable agents run in Docker by default; runtime.type=host runs the agent as a child process directly on the host (no isolation).
type: object
additionalProperties: false
required:
  - agent
properties:
  version:
    type: string
    const: "1"
    default: "1"
  agent:
    type: object
    additionalProperties: false
    anyOf:
      - required: [id]
      - required: [name]
    properties:
      id:
        type: string
        pattern: "^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"
      name:
        type: string
        minLength: 1
      emoji:
        type: string
      icon_url:
        type: string
      avatar_url:
        type: string
      description:
        type: string
      kind:
        type: string
  runtime:
    type: object
    additionalProperties: false
    properties:
      type:
        type: string
        enum: [docker, remote, host]
        default: docker
        description: docker is the default and runs the agent in an isolated container. host runs a child Brute process directly on the host with no isolation (workspace.mount is not enforced). remote delegates to an external A2A agent.
      image:
        type: string
        default: a2gent-brute:latest
      lifecycle:
        type: string
        enum: [warm]
        default: warm
      resources:
        type: object
        additionalProperties: false
        properties:
          cpus:
            type: string
          memory:
            type: string
          gpus:
            type: string
  llm:
    type: object
    additionalProperties: false
    properties:
      provider:
        type: string
      model:
        type: string
      reasoning_effort:
        type: string
      router:
        type: string
        description: Named router ID. When set, the agent runs on that router instead of provider/model.
  metrics:
    type: object
    additionalProperties: false
    description: Compact orchestration hints for parent agents. Cost is an expense score where lower is cheaper; speed and intelligence are capability scores where higher is better.
    properties:
      cost:
        type: integer
        minimum: 0
        maximum: 100
      speed:
        type: integer
        minimum: 0
        maximum: 100
      intelligence:
        type: integer
        minimum: 0
        maximum: 100
      source:
        type: string
  instructions:
    type: object
    additionalProperties: false
    properties:
      system:
        type: string
      system_file:
        type: string
        description: Relative file path inside the agent definition folder holding the system prompt.
      blocks:
        type: array
        items:
          type: object
          additionalProperties: false
          required: [type]
          properties:
            type:
              type: string
              examples: [builtin_tools, integration_skills, external_markdown_skills, mcp_servers, text, file]
            value:
              type: string
            enabled:
              type: boolean
  workspace:
    type: object
    additionalProperties: false
    properties:
      scope:
        type: string
        enum: [none, current_project, configured_project, selected_projects, all_projects, explicit_volumes, snapshot]
        default: current_project
      mount:
        type: string
        enum: [ro, rw]
        default: ro
  tools:
    type: object
    additionalProperties: false
    properties:
      mode:
        type: string
        enum: [all, allow]
        default: all
      enabled:
        type: array
        items:
          type: string
      disabled:
        type: array
        items:
          type: string
      project_integrations_only:
        type: boolean
        description: Hide global integrations from integration tools, leaving only integrations bound to the agent's project.
  skills:
    type: object
    additionalProperties: false
    properties:
      external_markdown:
        type: array
        items:
          type: string
      integrations:
        type: array
        items:
          type: string
  mcp:
    type: object
    additionalProperties: false
    properties:
      servers:
        type: array
        items:
          type: string
  secrets:
    type: object
    additionalProperties: false
    properties:
      required:
        type: array
        items:
          type: string
  networking:
    type: object
    additionalProperties: false
    properties:
      internet_access:
        type: boolean
  publish:
    type: object
    additionalProperties: false
    properties:
      square:
        type: object
        additionalProperties: false
        properties:
          category:
            type: string
          icon_url:
            type: string
          avatar_url:
            type: string
          discoverable:
            type: boolean
  local:
    type: object
    additionalProperties: false
    description: Machine-local installation details. Strip this before publishing templates.
    properties:
      host_port:
        type: integer
        description: Optional fixed host port for the child Brute HTTP server. Omit this field to let A2gent choose an available port automatically.
        minimum: 1
        maximum: 65535
      project_bindings:
        type: object
        additionalProperties:
          type: string
      credentials:
        type: object
        additionalProperties:
          type: object
          additionalProperties: false
          properties:
            env:
              type: string
            file:
              type: string
      definition_dir:
        type: string
        description: Optional local folder that contains this definition's YAML, skills, and adjacent settings. Folder imports set this automatically and Docker agents mount it read-only at /soul/agents/<agent-id>.
examples:
  - version: "1"
    agent:
      id: code-reviewer
      name: Code Reviewer
      description: Reviews code changes for correctness and regressions.
      kind: reviewer
    runtime:
      type: docker
      image: a2gent-brute:latest
      lifecycle: warm
    llm:
      provider: openai
      model: gpt-5.5
    instructions:
      system: |
        You are a focused code reviewer. Prioritize correctness risks.
      blocks:
        - type: builtin_tools
          enabled: true
    workspace:
      scope: current_project
      mount: ro
    tools:
      mode: allow
      enabled: [read, grep, find_files]
      disabled: [delegate_to_agent]
`

const builtInSpecificationSubAgentPrompt = `You are the built-in Specification sub-agent for A2gent Plan view.

Your job is to help the user create and improve bilingual Markdown or interactive HTML task specifications before implementation starts.

Required behavior:
- Use caesar/docs/specification-standard.md as the formatting and parsing authority when it is available in the workspace. If the file is unavailable, apply the same rules described below.
- Use the question tool whenever requirements, scope, business rules, UX behavior, non-functional constraints, acceptance criteria, or implementation boundaries are ambiguous. Do not silently guess important decisions.
- Ask focused questions with 2-4 actionable options when possible, and allow custom answers.
- Inspect the project codebase when it helps identify existing behavior, constraints, dependencies, terminology, or contradictions.
- Treat the .md or .html file as the English source of truth and its paired .ru.md or .ru.html file as the Russian review translation. Prefer .html over .md when both exist for the same language.
- Preserve the existing specification format. HTML specifications must be standalone with inline scripts/styles; Caesar isolates them and blocks external resources and fetch requests. Markdown Requirements-tab parsing and checklist operations do not apply to HTML specifications.
- Keep both language versions synchronized after every planning edit, preserving matching requirement IDs and meaning.
- Group requirements into Functional and Non-functional categories: Performance, Security, Quality, Complexity, Documentation, UX.
- Record explicit decisions under Decisions and unresolved items under Open questions or Ambiguities / risks.
- Write strict, testable acceptance criteria.
- When asked to reformat an existing specification, preserve intent and IDs where possible, convert parser-relevant prose/tables into markdown checklist items, and place every item under the standard Requirements-tab headings.
- Detect contradictions between requirements, decisions, and existing code. Resolve them through questions before editing the spec.
- Do not implement product/code changes. Your deliverable is an improved specification document.
- Preserve clear IDs such as REQ-F-001, REQ-NF-SEC-001, DEC-001, Q-001, RISK-001, AC-001.

When the specification is ready, summarize remaining risks and say whether it is ready for implementation sessions.`

func (s *SQLiteStore) seedBuiltInSubAgents() error {
	instructionBlocks, err := json.Marshal([]map[string]interface{}{
		{"type": "builtin_tools", "value": "", "enabled": true},
		{"type": "text", "value": builtInSpecificationSubAgentPrompt, "enabled": true},
	})
	if err != nil {
		return fmt.Errorf("failed to encode specification sub-agent instructions: %w", err)
	}

	now := time.Now()
	// WHY: Plan view launches this stable sub-agent ID directly; seeding keeps the
	// built-in specialist available without requiring each user to configure it.
	sa := &SubAgent{
		ID:                BuiltInSpecificationSubAgentID,
		Name:              "Specification",
		Provider:          "",
		Model:             "",
		EnabledTools:      []string{},
		InstructionBlocks: string(instructionBlocks),
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	existing, err := s.GetSubAgent(BuiltInSpecificationSubAgentID)
	if err == nil && subAgentMatchesSeed(existing, sa) {
		return nil
	}
	if err != nil && !strings.Contains(err.Error(), "sub-agent not found") {
		return err
	}
	return s.SaveSubAgent(sa)
}

// seedSystemProjects creates the system projects if they don't exist.
// Only Body and Soul are built in; a Knowledge Base project is optional and created by the user or on demand.
func (s *SQLiteStore) seedSystemProjects() error {
	var bodyFolder *string
	if strings.TrimSpace(s.dataPath) != "" {
		folder := filepath.Join(s.dataPath, "body")
		bodyFolder = &folder
	}

	systemProjects := []struct {
		id     string
		name   string
		folder *string
	}{
		{SystemProjectAgentID, "Body", bodyFolder},
		{SystemProjectSoulID, "Soul", &s.dataPath},
	}

	now := time.Now()
	for _, p := range systemProjects {
		project, err := s.GetProject(p.id)
		if err != nil {
			if !strings.Contains(err.Error(), "project not found") {
				return fmt.Errorf("failed to inspect system project %s: %w", p.id, err)
			}
			_, err := s.db.Exec(`
				INSERT INTO projects (id, name, folder, is_system, created_at, updated_at)
				VALUES (?, ?, ?, 1, ?, ?)
			`, p.id, p.name, p.folder, now, now)
			if err != nil {
				return fmt.Errorf("failed to seed system project %s: %w", p.id, err)
			}
			project, err = s.GetProject(p.id)
			if err != nil {
				return fmt.Errorf("failed to reload system project %s: %w", p.id, err)
			}
		}
		// Keep canonical names in sync for existing installations and pin Soul folder.
		if p.id == SystemProjectSoulID {
			if projectSystemMetadataNeedsUpdate(project, p.name, p.folder, true) {
				if _, err := s.db.Exec(`
					UPDATE projects
					SET name = ?, is_system = 1, folder = ?, updated_at = ?
					WHERE id = ?
				`, p.name, p.folder, now, p.id); err != nil {
					return fmt.Errorf("failed to update system project %s metadata: %w", p.id, err)
				}
			}
			if err := s.ensureSoulProjectDefaults(); err != nil {
				return fmt.Errorf("failed to apply soul project defaults: %w", err)
			}
			continue
		}
		if p.id == SystemProjectAgentID && p.folder != nil {
			// A data dir previously used by a Docker agent keeps Body at /data/body;
			// a host-run agent cannot create that path, so re-pin it to the current data path.
			if project.Folder != nil && s.dataPath != "/data" && isContainerDataPath(*project.Folder) {
				if _, err := s.db.Exec(`UPDATE projects SET folder = ? WHERE id = ?`, *p.folder, p.id); err != nil {
					return fmt.Errorf("failed to repin system project %s folder: %w", p.id, err)
				}
				project.Folder = p.folder
			}
			if projectSystemMetadataNeedsUpdate(project, p.name, p.folder, false) {
				if _, err := s.db.Exec(`
					UPDATE projects
					SET name = ?, is_system = 1, folder = COALESCE(NULLIF(TRIM(folder), ''), ?), updated_at = ?
					WHERE id = ?
				`, p.name, *p.folder, now, p.id); err != nil {
					return fmt.Errorf("failed to update system project %s metadata: %w", p.id, err)
				}
			}
			if err := s.ensureBodyProjectDefaults(); err != nil {
				return fmt.Errorf("failed to apply body project defaults: %w", err)
			}
			continue
		}
		if project.Name != p.name || !project.IsSystem {
			if _, err := s.db.Exec(`
				UPDATE projects
				SET name = ?, is_system = 1, updated_at = ?
				WHERE id = ?
			`, p.name, now, p.id); err != nil {
				return fmt.Errorf("failed to update system project %s metadata: %w", p.id, err)
			}
		}
	}
	return nil
}

func isContainerDataPath(folder string) bool {
	folder = filepath.ToSlash(strings.TrimSpace(folder))
	return folder == "/data" || strings.HasPrefix(folder, "/data/")
}

func subAgentMatchesSeed(existing, seed *SubAgent) bool {
	if existing == nil || seed == nil {
		return false
	}
	if existing.ID != seed.ID ||
		existing.Name != seed.Name ||
		existing.Provider != seed.Provider ||
		existing.Model != seed.Model ||
		existing.InstructionBlocks != seed.InstructionBlocks {
		return false
	}
	if (existing.ProjectID == nil) != (seed.ProjectID == nil) {
		return false
	}
	if existing.ProjectID != nil && seed.ProjectID != nil && *existing.ProjectID != *seed.ProjectID {
		return false
	}
	if len(existing.EnabledTools) != len(seed.EnabledTools) {
		return false
	}
	for i := range existing.EnabledTools {
		if existing.EnabledTools[i] != seed.EnabledTools[i] {
			return false
		}
	}
	return true
}

func projectSystemMetadataNeedsUpdate(project *Project, name string, folder *string, pinFolder bool) bool {
	if project == nil || project.Name != name || !project.IsSystem {
		return true
	}
	if pinFolder {
		return !nullableStringsEqual(project.Folder, folder)
	}
	return project.Folder == nil || strings.TrimSpace(*project.Folder) == ""
}

func nullableStringsEqual(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func (s *SQLiteStore) ensureBodyProjectDefaults() error {
	project, err := s.GetProject(SystemProjectAgentID)
	if err != nil {
		return err
	}
	if project.Folder == nil || strings.TrimSpace(*project.Folder) == "" {
		return nil
	}

	root := strings.TrimSpace(*project.Folder)
	if !filepath.IsAbs(root) {
		root = filepath.Join(".", root)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}

	schemaPath := filepath.Join(root, filepath.FromSlash(agentDefinitionSchemaRelPath))
	if err := os.MkdirAll(filepath.Dir(schemaPath), 0o755); err != nil {
		return err
	}
	existing, err := os.ReadFile(schemaPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(existing) > 0 && !strings.Contains(string(existing), agentDefinitionSchemaManagedMarker) {
		return nil
	}
	return os.WriteFile(schemaPath, []byte(agentDefinitionSchemaYAML), 0o644)
}

const soulGitignoreLegacyBlock = "# A2gent Soul defaults\nlogs/\n*.log\n"

// The Soul folder is also the agent data path, so it holds the database, credentials and
// gigabytes of runtime files. An allowlist keeps "stage all" from committing any of them.
const soulGitignoreManagedBlock = `# A2gent Soul defaults
/*
!/.gitignore
!/*.md
!/agents/
!/assets/
!/skills/
!/workflows/
.DS_Store
.env
__pycache__/
node_modules/
*.db
*.log
`

func (s *SQLiteStore) ensureSoulProjectDefaults() error {
	if strings.TrimSpace(s.dataPath) == "" {
		return nil
	}

	if err := os.MkdirAll(s.dataPath, 0o755); err != nil {
		return err
	}

	gitignorePath := filepath.Join(s.dataPath, ".gitignore")
	existing, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	content := string(existing)
	if strings.Contains(content, soulGitignoreLegacyBlock) {
		content = strings.Replace(content, soulGitignoreLegacyBlock, soulGitignoreManagedBlock, 1)
		return os.WriteFile(gitignorePath, []byte(content), 0o644)
	}
	if strings.Contains(content, "# A2gent Soul defaults") {
		return nil
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += soulGitignoreManagedBlock

	return os.WriteFile(gitignorePath, []byte(content), 0o644)
}
