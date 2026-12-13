package agentdef

import "testing"

func TestApplyOverlay(t *testing.T) {
	base := &Definition{Agent: AgentMeta{Name: "Coder"}, Runtime: Runtime{Type: RuntimeHost}, Local: Local{DefinitionDir: "/base"}, Instructions: Instructions{System: "base", SystemFile: "system.md", Blocks: []InstructionBlock{{Type: "text", Value: "one"}}}}
	overlay, err := ParseYAML([]byte(`extends: " coder "
instructions:
  system: extra
  blocks: [{type: text, value: two}]
`))
	if err != nil {
		t.Fatal(err)
	}
	merged := ApplyOverlay(base, overlay, "/extra")
	if merged.Agent.Name != "Coder" || merged.Agent.ID != "coder" || merged.Runtime.Type != RuntimeHost || merged.Local.DefinitionDir != "/base" || merged.Local.OverlayDir != "/extra" || merged.Instructions.System != "base\n\nextra" || merged.Instructions.SystemFile != "" || len(merged.Instructions.Blocks) != 2 || merged.Instructions.Blocks[1].Value != "two" {
		t.Fatalf("merged: %+v", merged)
	}
	merged.Instructions.Blocks[0].Value = "modified"
	if base.Instructions.Blocks[0].Value != "one" || base.Instructions.System != "base" || base.Local.OverlayDir != "" {
		t.Fatal("mutated base")
	}
}
