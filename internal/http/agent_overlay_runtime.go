package http

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/A2gent/brute/internal/agentdef"
)

const overlayPromptLabel = "a2gent.overlay_prompt"

func (s *Server) overlayFingerprint(def *agentdef.Definition) string {
	if def.Local.OverlayDir == "" {
		return ""
	}
	instructions, _ := json.Marshal(def.Instructions)
	return inheritedPromptsFingerprint(map[string]string{"instructions": string(instructions), "dir": def.Local.OverlayDir, "skills": s.appendAgentDefinitionSkillsSection("", def)})
}

func applyDockerOverlay(req *createLocalDockerAgentRequest, def *agentdef.Definition, workspace dockerWorkspaceBinding) {
	base := "/soul/agents/" + slugifyForDockerName(req.Name)
	if dir := def.Local.DefinitionDir; dir != "" {
		req.SystemPrompt = strings.ReplaceAll(req.SystemPrompt, dir, base)
	}
	dir := def.Local.OverlayDir
	if workspace.ProjectID != "" && !strings.Contains(req.SystemPrompt, dir) {
		return
	}
	for _, mount := range workspace.ProjectMounts {
		if pathWithinDirectory(dir, mount.HostPath) {
			rel, _ := filepath.Rel(mount.HostPath, dir)
			req.SystemPrompt = strings.ReplaceAll(req.SystemPrompt, dir, filepath.Join(mount.ContainerPath, rel))
			return
		}
	}
	target := base + "-overlay"
	req.Directories.Volumes = append(req.Directories.Volumes, localDockerAgentYAMLVolumeMount{HostPath: dir, ContainerPath: target, Mode: "ro"})
	req.SystemPrompt = strings.ReplaceAll(req.SystemPrompt, dir, target)
}
