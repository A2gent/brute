package http

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/agentdef"
	"github.com/A2gent/brute/internal/cloudsync"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/skills"
)

const (
	cloudKindPrompt = "prompt"
	cloudKindAgent  = "agent"
	cloudKindSkill  = "skill"

	cloudPromptFile = "prompt.txt"
	cloudAgentFile  = "agent.yaml"
	agentSkillsDir  = "skills"
)

// WHY: an explicit list, so a cloud item can never write an arbitrary setting
// and no setting with credentials is ever uploaded.
var cloudPrompts = []struct{ key, name string }{
	{globalSystemPromptSettingKey, "Global instructions"},
	{agentBaseSystemPromptSettingKey, "Agent instructions"},
	{agentInstructionBlocksSettingKey, "Instruction blocks"},
	{subAgentIdentityPromptSettingKey, "Sub-agent identity"},
	{subAgentBaseSystemPromptSettingKey, "Sub-agent base"},
	{gitCommitPromptTemplateSettingKey, "Git commit"},
	{gitPRDescriptionPromptTemplateSettingKey, "Pull request description"},
	{sessionSummaryPromptTemplateSettingKey, "Session summary"},
	{"AAGENT_CONTEXT_COMPACTION_PROMPT", "Context compaction"},
	{meetingSummaryPromptTemplateSettingKey, "Meeting summary"},
	{scheduleToCronPromptTemplateSettingKey, "Schedule to cron"},
	{scheduleToCronSystemPromptSettingKey, "Schedule to cron (system)"},
	{pronunciationSystemPromptSettingKey, "Pronunciation"},
}

var cloudEntityNamePattern = regexp.MustCompile(`^[\p{L}\p{N}_][\p{L}\p{N}_ .()+-]{0,127}$`)

type cloudRef struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type cloudEntity struct {
	cloudRef
	Name  string
	Group string
	Size  int64
	Hash  string
	read  func() (cloudsync.Files, int64, error)
	apply func(context.Context, cloudsync.Files) error
}

type cloudAgent struct {
	id, name, dir string
	def           *agentdef.Definition
}

type cloudCatalog struct {
	server    *Server
	settings  map[string]string
	agentsDir string
	skillsDir string
	agents    []cloudAgent
}

func (s *Server) loadCloudCatalog() (*cloudCatalog, error) {
	settings, err := s.store.GetSettings()
	if err != nil {
		return nil, err
	}
	catalog := &cloudCatalog{server: s, settings: settings, agentsDir: s.resolveGlobalAgentDefinitionsDirectory(settings), skillsDir: s.getSkillsFolder(settings)}
	if soul := s.soulProjectFolder(); soul != "" && catalog.skillsDir == soul {
		// WHY: without a configured folder getSkillsFolder falls back to the whole Soul.
		catalog.skillsDir = filepath.Join(soul, agentSkillsDir)
	}

	seen := map[string]bool{}
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		def, projectID, err := s.definitionByUnifiedAgentID(id, "")
		if err != nil || projectID != "" || def.Extends != "" || def.Runtime.Type == agentdef.RuntimeRemote {
			return
		}
		def.Agent.ID = id
		dir := def.Local.DefinitionDir
		// WHY: single-file definitions live directly in the catalog folder, which
		// must not be uploaded as if it belonged to one agent.
		if dir == "" || filepath.Clean(dir) == filepath.Clean(catalog.agentsDir) || !directoryExists(dir) {
			dir = ""
		}
		catalog.agents = append(catalog.agents, cloudAgent{id: id, name: firstNonEmpty(def.Agent.Name, id), dir: dir, def: def})
	}
	discovered, _ := discoverAgentDefinitionsInDirectory(catalog.agentsDir)
	for _, item := range discovered {
		add(item.ID)
	}
	records, err := s.store.ListAgentDefinitions()
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if s.replacementAgentID(record.ID, "") == "" {
			add(record.ID)
		}
	}
	subAgents, err := s.store.ListSubAgents()
	if err != nil {
		return nil, err
	}
	for _, sa := range subAgents {
		if s.replacementAgentID(sa.ID, "") == "" {
			add(sa.ID)
		}
	}
	return catalog, nil
}

func (c *cloudCatalog) agent(id string) *cloudAgent {
	for i := range c.agents {
		if c.agents[i].id == id {
			return &c.agents[i]
		}
	}
	return nil
}

// refs lists everything that exists locally.
func (c *cloudCatalog) refs() []cloudRef {
	refs := []cloudRef{}
	for _, prompt := range cloudPrompts {
		refs = append(refs, cloudRef{cloudKindPrompt, prompt.key})
	}
	for _, agent := range c.agents {
		refs = append(refs, cloudRef{cloudKindAgent, agent.id})
	}
	for _, name := range localSkillNames(c.skillsDir) {
		refs = append(refs, cloudRef{cloudKindSkill, name})
	}
	for _, agent := range c.agents {
		if agent.dir == "" {
			continue
		}
		for _, name := range localSkillNames(filepath.Join(agent.dir, agentSkillsDir)) {
			refs = append(refs, cloudRef{cloudKindSkill, agent.id + "/" + name})
		}
	}
	return refs
}

func localSkillNames(dir string) []string {
	names := []string{}
	if dir == "" || !directoryExists(dir) {
		return names
	}
	if err := skills.WalkDiscoverableSkillFiles(dir, func(_ string, rel string) error {
		name, _, _ := strings.Cut(rel, "/")
		names = append(names, name)
		return nil
	}); err != nil {
		logging.Warn("Cloud sync cannot list skills in %s: %v", dir, err)
	}
	return names
}

// entity resolves a local or cloud-only reference; it fails for references that
// must not be synced on this machine.
func (c *cloudCatalog) entity(ref cloudRef) (*cloudEntity, error) {
	switch ref.Kind {
	case cloudKindPrompt:
		return c.promptEntity(ref)
	case cloudKindAgent:
		return c.agentEntity(ref)
	case cloudKindSkill:
		return c.skillEntity(ref)
	}
	return nil, fmt.Errorf("unknown kind %q", ref.Kind)
}

func (c *cloudCatalog) promptEntity(ref cloudRef) (*cloudEntity, error) {
	for _, prompt := range cloudPrompts {
		if prompt.key != ref.Key {
			continue
		}
		return &cloudEntity{
			cloudRef: ref,
			Name:     prompt.name,
			read: func() (cloudsync.Files, int64, error) {
				value := c.settings[ref.Key]
				if strings.TrimSpace(value) == "" {
					return nil, 0, nil
				}
				return cloudsync.Files{cloudPromptFile: {Data: []byte(value)}}, int64(len(value)), nil
			},
			apply: func(_ context.Context, files cloudsync.Files) error {
				file, ok := files[cloudPromptFile]
				if !ok {
					return errors.New("cloud copy has no prompt")
				}
				settings, err := c.server.store.GetSettings()
				if err != nil {
					return err
				}
				customEnv, err := loadCustomEnv(c.server.store)
				if err != nil {
					return err
				}
				settings[ref.Key] = string(file.Data)
				return c.server.saveSettingsWithSessionSummaryPrompt(settings, customEnv)
			},
		}, nil
	}
	return nil, fmt.Errorf("unknown prompt %q", ref.Key)
}

func (c *cloudCatalog) agentEntity(ref cloudRef) (*cloudEntity, error) {
	if !cloudEntityNamePattern.MatchString(ref.Key) {
		return nil, fmt.Errorf("invalid agent id %q", ref.Key)
	}
	entity := &cloudEntity{cloudRef: ref, Name: ref.Key}
	agent := c.agent(ref.Key)
	if agent != nil {
		entity.Name = agent.name
	}
	entity.read = func() (cloudsync.Files, int64, error) {
		if agent == nil {
			return nil, 0, nil
		}
		return agent.files()
	}
	entity.apply = func(ctx context.Context, files cloudsync.Files) error {
		return c.installAgent(ctx, ref.Key, agent, files)
	}
	return entity, nil
}

// files renders the effective definition, because a stored record wins over
// agent.yaml on disk, plus everything else in the definition folder.
func (a *cloudAgent) files() (cloudsync.Files, int64, error) {
	def := agentdef.StripLocal(a.def)
	files := cloudsync.Files{}
	var size int64
	if a.dir == "" {
		system, err := resolveAgentDefinitionSystemPrompt(a.def)
		if err != nil {
			return nil, 0, err
		}
		def.Instructions.System, def.Instructions.SystemFile = system, ""
	} else {
		skip := []string{agentSkillsDir}
		if config, err := resolveLocalDockerAgentYAMLDirectoryConfigFile(a.dir); err == nil {
			skip = append(skip, filepath.Base(config))
		}
		var err error
		if files, size, err = cloudsync.ReadDir(a.dir, skip...); err != nil {
			return nil, size, err
		}
		if def.Instructions.SystemFile != "" {
			def.Instructions.System = ""
		}
	}
	raw, err := agentdef.ToYAML(def)
	if err != nil {
		return nil, 0, err
	}
	files[cloudAgentFile] = cloudsync.File{Data: raw}
	return files, size + int64(len(raw)), nil
}

func (c *cloudCatalog) installAgent(ctx context.Context, id string, existing *cloudAgent, files cloudsync.Files) error {
	def, err := agentdef.ParseYAML(files[cloudAgentFile].Data)
	if err != nil {
		return err
	}
	if def.Agent.ID != id || def.Extends != "" || projectIDFromDefinition(def) != nil {
		return fmt.Errorf("cloud copy is not a global definition of agent %q", id)
	}
	if def.Runtime.Type == agentdef.RuntimeRemote {
		return errors.New("remote agents cannot be synced")
	}
	if systemFile := def.Instructions.SystemFile; systemFile != "" {
		if _, ok := files[filepath.ToSlash(filepath.Clean(systemFile))]; !ok {
			return fmt.Errorf("cloud copy misses %s", systemFile)
		}
	}
	if err := c.server.validateDockerDefinitionWorkspaceBindings(def); err != nil {
		return err
	}
	if c.agentsDir == "" {
		return errors.New("agent definitions folder is not configured")
	}

	dir := filepath.Join(c.agentsDir, id)
	def.Local = agentdef.Local{}
	current := cloudsync.Files{}
	if existing != nil {
		def.Local = existing.def.Local
		if existing.dir != "" {
			dir = existing.dir
			if current, _, err = existing.files(); err != nil {
				return err
			}
			if config, configErr := resolveLocalDockerAgentYAMLDirectoryConfigFile(dir); configErr == nil && filepath.Base(config) != cloudAgentFile {
				file, readErr := cloudsync.ReadFile(config)
				if readErr != nil {
					return readErr
				}
				current[filepath.Base(config)] = file
			}
		}
	}
	if err := cloudsync.Replace(dir, current, files); err != nil {
		return err
	}
	def.Local.DefinitionDir = dir
	_, _, err = c.server.importDockerAgentDefinition(ctx, def)
	return err
}

func (c *cloudCatalog) skillEntity(ref cloudRef) (*cloudEntity, error) {
	dir, name, group := c.skillsDir, ref.Key, ""
	if agentID, skill, nested := strings.Cut(ref.Key, "/"); nested {
		dir, name, group = "", skill, agentID
		if !cloudEntityNamePattern.MatchString(agentID) {
			return nil, fmt.Errorf("invalid agent id %q", agentID)
		}
		if agent := c.agent(agentID); agent != nil {
			group = agent.name
			if agent.dir != "" {
				dir = filepath.Join(agent.dir, agentSkillsDir)
			}
		}
	}
	if !cloudEntityNamePattern.MatchString(name) {
		return nil, fmt.Errorf("invalid skill name %q", name)
	}
	ext := strings.ToLower(filepath.Ext(name))
	singleFile := ext == ".md" || ext == ".markdown"
	target := filepath.Join(dir, name)

	read := func() (cloudsync.Files, int64, error) {
		if dir == "" {
			return nil, 0, nil
		}
		if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		if !singleFile {
			return cloudsync.ReadDir(target)
		}
		file, err := cloudsync.ReadFile(target)
		if err != nil {
			return nil, 0, err
		}
		return cloudsync.Files{name: file}, int64(len(file.Data)), nil
	}
	return &cloudEntity{
		cloudRef: ref,
		Name:     strings.TrimSuffix(name, filepath.Ext(name)),
		Group:    group,
		read:     read,
		apply: func(_ context.Context, files cloudsync.Files) error {
			if dir == "" {
				if group != "" {
					return fmt.Errorf("download agent %q first", group)
				}
				return errors.New("skills folder is not configured")
			}
			current, _, err := read()
			if err != nil {
				return err
			}
			if !singleFile {
				return cloudsync.Replace(target, current, files)
			}
			if _, ok := files[name]; !ok || len(files) != 1 {
				return errors.New("cloud copy is not a single-file skill")
			}
			return cloudsync.Replace(dir, current, files)
		},
	}, nil
}

// backupCloudEntity keeps the replaced local version, since downloads
// overwrite hand-written prompts and skills.
func (s *Server) backupCloudEntity(ref cloudRef, files cloudsync.Files) error {
	if len(files) == 0 {
		return nil
	}
	raw, err := cloudsync.Pack(files)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.config.DataPath, "backups", "cloud-sync")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("%s-%s-%s.tar.gz", time.Now().Format("20060102-150405.000"), ref.Kind, strings.ReplaceAll(ref.Key, "/", "--"))
	return os.WriteFile(filepath.Join(dir, name), raw, 0o600)
}
