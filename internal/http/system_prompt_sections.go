package http

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

type promptLayer int

const (
	promptLayerStatic promptLayer = iota
	promptLayerProject
	promptLayerSession
)

const (
	textInstructionBlockType     = "text"
	fileInstructionBlockType     = "file"
	projectInstructionSectionID  = "project_instruction"
	environmentContextBlockType  = "environment_context"
	routerRulesBlockType         = "router_rules"
	projectDatabasesBlockType    = "project_databases"
	subAgentsBlockType           = "sub_agents"
	externalAgentsBlockType      = "external_agents"
	worktreeBlockType            = "worktree"
	worktreeOnDemandSectionID    = "worktree_on_demand"
	worktreeLocationSectionID    = "worktree_location"
	enabledToolsBlockType        = "enabled_tools"
	sqlQueryToolName             = "sql_query"
	subAgentBuiltInToolsBlockDoc = "Controls whether built-in tool guidance is included in the base system prompt."
	additionalInstructionsHeader = "\n\nApply these additional instructions in order:\n\n"
	enabledToolsDeltaHeader      = "Guidance for tools enabled later in this session:"
)

var (
	worktreeWriteToolNames = []string{"edit", "write", "replace_lines", "insert_lines", "bash"}
	routerRulesToolNames   = []string{"bash", "code_execution"}
)

type promptCtx struct {
	server              *Server
	sess                *session.Session
	settings            map[string]string
	subAgent            *storage.SubAgent
	toolSet             *promptToolSet
	hint                func(string) string
	blocks              []configuredInstructionBlock
	builtInToolsEnabled bool
	block               configuredInstructionBlock
	number              int
}

type promptOutput struct {
	text  string
	block *systemPromptBlockSnapshot
}

type promptSection struct {
	ID              string
	Layer           promptLayer
	RequiresAnyTool []string
	When            func(*promptCtx) bool
	Render          func(*promptCtx) promptOutput
	Delta           func(*promptCtx, []string) string
}

type plannedPromptSection struct {
	section    promptSection
	block      configuredInstructionBlock
	number     int
	configured bool
}

type renderedPromptSection struct {
	key     string
	section promptSection
	text    string
	block   *systemPromptBlockSnapshot
}

var promptSectionRegistry = []promptSection{
	{ID: globalSystemPromptBlockType, Layer: promptLayerStatic, When: isMainAgentPrompt, Render: renderGlobalPromptSection},
	{ID: builtInToolsInstructionBlockType, Layer: promptLayerStatic, Render: renderBuiltInToolsSection, Delta: renderEnabledToolsDelta},
	{ID: textInstructionBlockType, Layer: promptLayerStatic, Render: renderTextInstructionSection},
	{ID: fileInstructionBlockType, Layer: promptLayerStatic, Render: renderFileInstructionSection},
	{ID: externalMarkdownSkillsInstructionBlockType, Layer: promptLayerStatic, Render: renderExternalMarkdownSkillsSection},
	{ID: routerRulesBlockType, Layer: promptLayerStatic, RequiresAnyTool: routerRulesToolNames, When: isSoulProjectPrompt, Render: func(c *promptCtx) promptOutput {
		return standalonePromptOutput(routerRulesBlockType, c.server.resolveRouterRulesSection())
	}},
	{ID: externalAgentsBlockType, Layer: promptLayerStatic, RequiresAnyTool: []string{externalDelegateToolID, externalDiscoverToolID}, When: isMainAgentPrompt, Render: func(c *promptCtx) promptOutput {
		section, _ := c.server.resolveExternalAgentsSection(c.settings)
		return standalonePromptOutput(externalAgentsBlockType, section)
	}},
	{ID: integrationSkillsInstructionBlockType, Layer: promptLayerProject, Render: renderIntegrationSkillsSection},
	{ID: mcpServersInstructionBlockType, Layer: promptLayerProject, RequiresAnyTool: []string{mcpListToolsToolName, mcpCallToolName}, Render: renderMCPServersSection},
	{ID: projectInstructionSectionID, Layer: promptLayerProject, When: isMainAgentPrompt, Render: renderProjectInstructionSection},
	{ID: projectDatabasesBlockType, Layer: promptLayerProject, RequiresAnyTool: []string{sqlQueryToolName}, Render: func(c *promptCtx) promptOutput {
		return standalonePromptOutput(projectDatabasesBlockType, c.server.resolveProjectDatabasesSection(c.sess))
	}},
	{ID: subAgentsBlockType, Layer: promptLayerProject, RequiresAnyTool: []string{delegateToolName}, When: isMainAgentPrompt, Render: func(c *promptCtx) promptOutput {
		section, _ := c.server.resolveSubAgentsSection(c.sess)
		return standalonePromptOutput(subAgentsBlockType, section)
	}},
	{ID: environmentContextBlockType, Layer: promptLayerSession, Render: func(c *promptCtx) promptOutput {
		section, _ := c.server.resolveEnvironmentContextSection(c.sess)
		return standalonePromptOutput(environmentContextBlockType, section)
	}},
	{ID: worktreeBlockType, Layer: promptLayerSession, RequiresAnyTool: worktreeWriteToolNames, Render: func(c *promptCtx) promptOutput {
		return standalonePromptOutput(worktreeBlockType, c.server.resolveWorktreeSection(c.sess))
	}},
	{ID: worktreeOnDemandSectionID, Layer: promptLayerSession, RequiresAnyTool: []string{sessionWorktreeCreateToolName}, Render: func(c *promptCtx) promptOutput {
		return standalonePromptOutput(worktreeBlockType, c.server.resolveWorktreeOnDemandSection(c.sess))
	}},
	{ID: worktreeLocationSectionID, Layer: promptLayerSession, When: func(c *promptCtx) bool {
		return !c.toolSet.hasAny(worktreeWriteToolNames...)
	}, Render: func(c *promptCtx) promptOutput {
		return standalonePromptOutput(worktreeBlockType, c.server.resolveWorktreeLocationSection(c.sess))
	}},
	{ID: runModeInstructionBlockType, Layer: promptLayerSession, When: func(c *promptCtx) bool {
		return c.toolSet.isReadOnly()
	}, Render: renderReadOnlyRunSection},
}

var promptSectionOrder = []string{
	globalSystemPromptBlockType,
	builtInToolsInstructionBlockType,
	routerRulesBlockType,
	externalAgentsBlockType,
	projectDatabasesBlockType,
	subAgentsBlockType,
	environmentContextBlockType,
	worktreeBlockType,
	worktreeOnDemandSectionID,
	worktreeLocationSectionID,
	runModeInstructionBlockType,
}

func promptSectionByID(id string) promptSection {
	for _, section := range promptSectionRegistry {
		if section.ID == id {
			return section
		}
	}
	return promptSectionByID(textInstructionBlockType)
}

func configuredPromptSection(blockType string) promptSection {
	switch blockType {
	case fileInstructionBlockType, integrationSkillsInstructionBlockType, externalMarkdownSkillsInstructionBlockType, mcpServersInstructionBlockType:
		return promptSectionByID(blockType)
	}
	return promptSectionByID(textInstructionBlockType)
}

func isMainAgentPrompt(c *promptCtx) bool {
	return c.subAgent == nil
}

func isSoulProjectPrompt(c *promptCtx) bool {
	return sessionProjectIDForPrompt(c.sess) == storage.SystemProjectSoulID
}

func standalonePromptOutput(blockType string, section string) promptOutput {
	section = strings.TrimSpace(section)
	if section == "" {
		return promptOutput{}
	}
	return promptOutput{text: section, block: &systemPromptBlockSnapshot{
		Type:            blockType,
		Enabled:         true,
		ResolvedContent: section,
		EstimatedTokens: estimateTokensApprox(section),
	}}
}

func parseInstructionBlocks(raw string, source string) []configuredInstructionBlock {
	blocks := []configuredInstructionBlock{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return blocks
	}
	if err := json.Unmarshal([]byte(raw), &blocks); err != nil {
		logging.Warn("Failed to parse %s: %v", source, err)
		return []configuredInstructionBlock{}
	}
	return blocks
}

func withDefaultInstructionBlocks(blocks []configuredInstructionBlock, defaultEnabled bool) []configuredInstructionBlock {
	present := map[string]bool{}
	for _, block := range blocks {
		present[strings.TrimSpace(block.Type)] = true
	}
	prefixed := make([]configuredInstructionBlock, 0, 4+len(blocks))
	for _, blockType := range []string{builtInToolsInstructionBlockType, integrationSkillsInstructionBlockType, externalMarkdownSkillsInstructionBlockType, mcpServersInstructionBlockType} {
		if present[blockType] {
			continue
		}
		block := configuredInstructionBlock{Type: blockType}
		if !defaultEnabled {
			disabled := false
			block.Enabled = &disabled
		}
		prefixed = append(prefixed, block)
	}
	return append(prefixed, blocks...)
}

func instructionBlockEnabled(block configuredInstructionBlock) bool {
	return block.Enabled == nil || *block.Enabled
}

func builtInToolsBlockEnabled(blocks []configuredInstructionBlock, fallback bool) bool {
	for _, block := range blocks {
		if strings.TrimSpace(block.Type) == builtInToolsInstructionBlockType {
			return instructionBlockEnabled(block)
		}
	}
	return fallback
}

func (s *Server) promptHintLookup(sess *session.Session) func(string) string {
	resolved := false
	manager := s.toolManager
	return func(name string) string {
		if !resolved {
			resolved = true
			if sess != nil && s.toolManager != nil && s.store != nil {
				manager = s.toolManagerForSession(sess)
			}
		}
		return manager.PromptHint(name)
	}
}

func (s *Server) newPromptCtx(sess *session.Session, settings map[string]string, subAgent *storage.SubAgent, toolSet *promptToolSet) (*promptCtx, string) {
	if settings == nil {
		settings = map[string]string{}
	}
	c := &promptCtx{server: s, sess: sess, settings: settings, subAgent: subAgent, toolSet: toolSet, hint: s.promptHintLookup(sess)}
	if subAgent == nil {
		blocks := parseInstructionBlocks(settings[agentInstructionBlocksSettingKey], agentInstructionBlocksSettingKey)
		c.blocks = withDefaultInstructionBlocks(filterGlobalInstructionBlocks(blocks), true)
		c.builtInToolsEnabled = builtInToolsBlockEnabled(c.blocks, true)
		return c, resolveMainAgentBasePrompt(settings)
	}
	blocks := []configuredInstructionBlock{}
	if raw := strings.TrimSpace(subAgent.InstructionBlocks); raw != "[]" {
		blocks = parseInstructionBlocks(raw, "sub-agent instruction_blocks for "+subAgent.ID)
	}
	if len(blocks) == 0 {
		blocks = []configuredInstructionBlock{{Type: builtInToolsInstructionBlockType}}
	}
	c.blocks = withDefaultInstructionBlocks(blocks, false)
	c.builtInToolsEnabled = builtInToolsBlockEnabled(c.blocks, false)
	return c, subAgentPromptPrefix(settings, subAgent.Name, c.builtInToolsEnabled)
}

func (c *promptCtx) plan() []plannedPromptSection {
	plan := make([]plannedPromptSection, 0, len(promptSectionOrder)+len(c.blocks))
	number := 0
	addConfigured := func(section promptSection, block configuredInstructionBlock) {
		number++
		plan = append(plan, plannedPromptSection{section: section, block: block, number: number, configured: true})
	}
	for _, id := range promptSectionOrder {
		plan = append(plan, plannedPromptSection{section: promptSectionByID(id)})
		if id != builtInToolsInstructionBlockType {
			continue
		}
		for _, block := range c.blocks {
			blockType := strings.TrimSpace(block.Type)
			if blockType == builtInToolsInstructionBlockType {
				continue
			}
			addConfigured(configuredPromptSection(blockType), block)
		}
		if c.subAgent == nil {
			for _, block := range c.server.resolveProjectInstructionBlocks(c.sess) {
				addConfigured(promptSectionByID(projectInstructionSectionID), block)
			}
		}
	}
	sort.SliceStable(plan, func(i, j int) bool {
		return plan[i].section.Layer < plan[j].section.Layer
	})
	return plan
}

func (c *promptCtx) toolsAvailable(names []string) bool {
	required := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			required = append(required, name)
		}
	}
	return len(required) == 0 || c.toolSet.hasAny(required...)
}

func (c *promptCtx) blockSnapshot() systemPromptBlockSnapshot {
	return systemPromptBlockSnapshot{
		Type:    strings.TrimSpace(c.block.Type),
		Value:   strings.TrimSpace(c.block.Value),
		Enabled: instructionBlockEnabled(c.block),
	}
}

func (c *promptCtx) render(planned plannedPromptSection) promptOutput {
	step := *c
	step.block = planned.block
	step.number = planned.number
	section := planned.section
	available := step.toolsAvailable(section.RequiresAnyTool) && (section.When == nil || section.When(&step))
	if !planned.configured {
		if !available {
			return promptOutput{}
		}
		return section.Render(&step)
	}
	if !available || !instructionBlockEnabled(planned.block) || !step.toolsAvailable(planned.block.RequiresTools) {
		bare := step.blockSnapshot()
		return promptOutput{block: &bare}
	}
	return section.Render(&step)
}

func (c *promptCtx) renderSections() []renderedPromptSection {
	plan := c.plan()
	rendered := make([]renderedPromptSection, 0, len(plan))
	for _, planned := range plan {
		out := c.render(planned)
		if out.text == "" && out.block == nil {
			continue
		}
		key := planned.section.ID
		if planned.configured {
			key = fmt.Sprintf("%s#%d", key, planned.number)
		}
		rendered = append(rendered, renderedPromptSection{key: key, section: planned.section, text: out.text, block: out.block})
	}
	return rendered
}

func (c *promptCtx) compose(basePrompt string) *systemPromptSnapshot {
	sections := make([]string, 0)
	blocks := make([]systemPromptBlockSnapshot, 0)
	for _, rendered := range c.renderSections() {
		if rendered.text != "" {
			sections = append(sections, rendered.text)
		}
		if rendered.block != nil {
			blocks = append(blocks, *rendered.block)
		}
	}
	combinedPrompt := basePrompt
	if len(sections) > 0 {
		combinedPrompt = strings.TrimSpace(basePrompt) + additionalInstructionsHeader + strings.Join(sections, "\n\n")
	} else if c.subAgent == nil {
		if appendPrompt := strings.TrimSpace(os.Getenv("AAGENT_SYSTEM_PROMPT_APPEND")); appendPrompt != "" {
			combinedPrompt = strings.TrimSpace(basePrompt) + "\n\n" + appendPrompt
		}
	}
	return &systemPromptSnapshot{
		BasePrompt:        basePrompt,
		CombinedPrompt:    combinedPrompt,
		BaseEstimated:     estimateTokensApprox(basePrompt),
		CombinedEstimated: estimateTokensApprox(combinedPrompt),
		Blocks:            blocks,
	}
}

func (c *promptCtx) appendToolDelta(frozen *systemPromptSnapshot, added []string) *systemPromptSnapshot {
	previous := *c
	previous.toolSet = c.toolSet.restrictedTo(frozen.ToolNames)
	before := map[string]string{}
	for _, rendered := range previous.renderSections() {
		before[rendered.key] = rendered.text
	}
	expanded := *frozen
	expanded.Blocks = append([]systemPromptBlockSnapshot{}, frozen.Blocks...)
	for _, rendered := range c.renderSections() {
		if rendered.text == "" || before[rendered.key] == rendered.text {
			continue
		}
		text, blockType := rendered.text, rendered.section.ID
		if rendered.block != nil {
			blockType = rendered.block.Type
		}
		if rendered.section.Delta != nil {
			text, blockType = rendered.section.Delta(c, added), enabledToolsBlockType
		}
		if text == "" {
			continue
		}
		expanded.CombinedPrompt = strings.TrimSpace(expanded.CombinedPrompt) + "\n\n" + text
		expanded.Blocks = append(expanded.Blocks, systemPromptBlockSnapshot{
			Type:            blockType,
			Enabled:         true,
			ResolvedContent: text,
			EstimatedTokens: estimateTokensApprox(text),
		})
	}
	expanded.CombinedEstimated = estimateTokensApprox(expanded.CombinedPrompt)
	return &expanded
}

func renderGlobalPromptSection(c *promptCtx) promptOutput {
	globalPrompt := resolveGlobalSystemPrompt(c.settings)
	if globalPrompt == "" {
		return promptOutput{}
	}
	section := "Global instructions (apply to every agent):\n" + globalPrompt
	return promptOutput{text: section, block: &systemPromptBlockSnapshot{
		Type:            globalSystemPromptBlockType,
		Enabled:         true,
		ResolvedContent: globalPrompt,
		EstimatedTokens: estimateTokensApprox(section),
	}}
}

func renderBuiltInToolsSection(c *promptCtx) promptOutput {
	if c.subAgent != nil && !c.builtInToolsEnabled {
		return promptOutput{block: &systemPromptBlockSnapshot{
			Type:            builtInToolsInstructionBlockType,
			ResolvedContent: subAgentBuiltInToolsBlockDoc,
		}}
	}
	guidance, usingDefault := c.server.builtInToolsGuidance(c.settings, c.toolSet, c.hint)
	guidance = strings.TrimSpace(guidance)
	rendered := ""
	if c.builtInToolsEnabled && guidance != "" {
		rendered = "Built-in tools guidance:\n" + guidance
	}
	return promptOutput{text: rendered, block: &systemPromptBlockSnapshot{
		Type:            builtInToolsInstructionBlockType,
		Enabled:         c.builtInToolsEnabled,
		ResolvedContent: guidance,
		EstimatedTokens: builtInToolsEstimatedTokens(c.builtInToolsEnabled, usingDefault, rendered),
	}}
}

func renderEnabledToolsDelta(c *promptCtx, added []string) string {
	if !c.builtInToolsEnabled || len(added) == 0 {
		return ""
	}
	hints := toolPromptHints(added, c.hint)
	if len(hints) == 0 {
		return ""
	}
	return enabledToolsDeltaHeader + "\n" + strings.Join(hints, "\n")
}

func renderTextInstructionSection(c *promptCtx) promptOutput {
	block := c.blockSnapshot()
	if block.Value == "" {
		return promptOutput{block: &block}
	}
	block.Type = textInstructionBlockType
	block.ResolvedContent = block.Value
	rendered := fmt.Sprintf("Instruction block %d (text):\n%s", c.number, block.Value)
	block.EstimatedTokens = estimateTokensApprox(rendered)
	return promptOutput{text: rendered, block: &block}
}

func renderFileInstructionSection(c *promptCtx) promptOutput {
	block := c.blockSnapshot()
	if block.Value == "" {
		return promptOutput{block: &block}
	}
	block.SourcePath = block.Value
	rendered := ""
	content, err := c.server.readInstructionFileBlock(block.Value)
	if err != nil {
		block.Error = err.Error()
		rendered = fmt.Sprintf("Instruction block %d (file):\nUnable to load file %s: %s", c.number, block.Value, err.Error())
	} else {
		block.ResolvedContent = content
		rendered = fmt.Sprintf("Instruction block %d (file):\n%s", c.number, content)
	}
	block.EstimatedTokens = estimateTokensApprox(rendered)
	return promptOutput{text: rendered, block: &block}
}

func renderExternalMarkdownSkillsSection(c *promptCtx) promptOutput {
	block := c.blockSnapshot()
	section, estimatedTokens, resolveErr := c.server.resolveExternalMarkdownSkillsSection(c.settings, c.number)
	block.ResolvedContent = section
	block.Error = resolveErr
	if section != "" {
		block.EstimatedTokens = estimatedTokens
	}
	return promptOutput{text: section, block: &block}
}

func renderIntegrationSkillsSection(c *promptCtx) promptOutput {
	block := c.blockSnapshot()
	section, resolveErr := c.server.resolveIntegrationSkillsSection(c.sess, c.toolSet)
	block.ResolvedContent = section
	block.Error = resolveErr
	block.EstimatedTokens = estimateTokensApprox(section)
	return promptOutput{text: section, block: &block}
}

func renderMCPServersSection(c *promptCtx) promptOutput {
	block := c.blockSnapshot()
	section, estimatedTokens, resolveErr := c.server.resolveMCPServersSection(c.number, sessionProjectIDForPrompt(c.sess))
	block.ResolvedContent = section
	block.Error = resolveErr
	if section != "" {
		block.EstimatedTokens = estimatedTokens
	}
	return promptOutput{text: section, block: &block}
}

func renderProjectInstructionSection(c *promptCtx) promptOutput {
	block := c.blockSnapshot()
	section, sourcePath, estimatedTokens, resolveErr := c.server.resolveProjectInstructionBlockSection(c.sess, block.Type, block.Value, c.number)
	block.SourcePath = sourcePath
	block.ResolvedContent = section
	block.Error = resolveErr
	block.EstimatedTokens = estimatedTokens
	return promptOutput{text: section, block: &block}
}

func renderReadOnlyRunSection(c *promptCtx) promptOutput {
	section, block, ok := readOnlyRunPromptSection(c.toolSet)
	if !ok {
		return promptOutput{}
	}
	return promptOutput{text: section, block: &block}
}
