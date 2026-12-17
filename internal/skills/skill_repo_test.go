package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for path, content := range files {
		fullPath := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func assertInstalled(t *testing.T, result InstallResult, dir, installed, skipped string) {
	t.Helper()
	names := make([]string, 0, len(result.Installed))
	for _, skill := range result.Installed {
		if skill.Path != filepath.Join(dir, skill.Name) {
			t.Errorf("unexpected path of %q: %s", skill.Name, skill.Path)
		}
		names = append(names, skill.Name)
	}
	if got := strings.Join(names, ","); got != installed {
		t.Errorf("installed %q, want %q", got, installed)
	}
	if got := strings.Join(result.Skipped, ","); result.Skipped == nil || got != skipped {
		t.Errorf("skipped %#v, want %q", result.Skipped, skipped)
	}
}

func grillRepo() map[string]string {
	return map[string]string{
		"README.md":                              "Call the Skill tool with \"unrelated\".",
		"skills/talk/grill-me/SKILL.md":          "---\nname: grill-me\n---\nCall the Skill tool twice, for \"grilling\" and `domain modeling`, not \"missing\" or \" \".",
		"skills/talk/grilling/SKILL.md":          "---\nname: grilling\n---\nSee [spec](../to-spec/SKILL.md#top), ../../../README.md and ../nowhere/.",
		"skills/talk/to-spec/SKILL.md":           "---\nname: to-spec\n---\nRead [more](references/more.md). The word \"unrelated\" is not a call.",
		"skills/talk/to-spec/references/more.md": "Then use the `Skill` tool with `grill-me`.",
		"skills/code/modeling/SKILL.md":          "---\nname: domain modeling\n---\nCall the Skill tool with \"domain-modeling\".",
		"skills/code/unrelated/SKILL.md":         "---\nname: unrelated\n---\n",
		"skills/code/undeclared/SKILL.md":        "No name.",
	}
}

func TestInstallSkillsShInstallsTransitiveDependencies(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkillsSh("acme/tools/grill-me", dir, fakeClone(t, grillRepo()))
	if err != nil {
		t.Fatal(err)
	}
	assertInstalled(t, result, dir, "grill-me,grilling,domain-modeling,to-spec", "")
	if result.Path != filepath.Join(dir, "grill-me") {
		t.Errorf("unexpected path %s", result.Path)
	}
	assertOnlyEntries(t, dir, "domain-modeling", "grill-me", "grilling", "to-spec")
}

func TestInstallSkillsShResolvesLinksWrittenForInstalledLayout(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkillsSh("acme/tools/ea", dir, fakeClone(t, map[string]string{
		"skills/draft/ea/SKILL.md":            "---\nname: ea\n---\nRun `../retro/SKILL.md`, see ../../draft and ../../code.",
		"skills/draft/ea/references/steps.md": "Break it down with ../../to-tickets/SKILL.md and ../SKILL.md.",
		"skills/code/retro/SKILL.md":          "---\nname: retro\n---\n",
		"skills/code/to-tickets/SKILL.md":     "---\nname: to-tickets\n---\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertInstalled(t, result, dir, "ea,retro,to-tickets", "")
}

func TestInstallSkillsShIgnoresLinksToRootSkill(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkillsSh("acme/tools/pdf", dir, fakeClone(t, map[string]string{
		"SKILL.md":            "---\nname: everything\n---\n",
		"skills/pdf/SKILL.md": "---\nname: pdf\n---\nSee ../../LICENSE.",
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertInstalled(t, result, dir, "pdf", "")
}

func TestInstallSkillsShKeepsNestedSkillInBothPlaces(t *testing.T) {
	dir := t.TempDir()
	result, err := InstallSkillsSh("acme/tools/cloud", dir, fakeClone(t, map[string]string{
		"skills/cloud/SKILL.md":       "---\nname: cloud\n---\nCall the Skill tool with \"azure\".",
		"skills/cloud/azure/SKILL.md": "---\nname: azure\n---\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertInstalled(t, result, dir, "cloud,azure", "")
	assertOnlyEntries(t, filepath.Join(dir, "cloud"), "SKILL.md", "azure")
}

func TestInstallSkillsShRepairsMissingDependencies(t *testing.T) {
	dir := t.TempDir()
	writeSkillFiles(t, dir, map[string]string{"grill-me/SKILL.md": "mine", "to-spec/skill.md": "mine"})

	result, err := InstallSkillsSh("acme/tools/grill-me", dir, fakeClone(t, grillRepo()))
	if err != nil {
		t.Fatal(err)
	}
	assertInstalled(t, result, dir, "grilling,domain-modeling", "grill-me,to-spec")
	if content, _ := os.ReadFile(filepath.Join(dir, "grill-me", "SKILL.md")); string(content) != "mine" {
		t.Errorf("installed skill was overwritten: %q", content)
	}

	if _, err := InstallSkillsSh("acme/tools/grill-me", dir, fakeClone(t, grillRepo())); !errors.Is(err, ErrAlreadyInstalled) {
		t.Fatalf("expected ErrAlreadyInstalled, got %v", err)
	}
	assertOnlyEntries(t, dir, "domain-modeling", "grill-me", "grilling", "to-spec")
}

func TestInstallSkillsShConflictLeavesDiskUntouched(t *testing.T) {
	for _, id := range []string{"acme/tools/grill-me", "acme/tools"} {
		t.Run(id, func(t *testing.T) {
			dir := t.TempDir()
			writeSkillFiles(t, dir, map[string]string{"to-spec/app.db": "data"})

			_, err := InstallSkillsSh(id, dir, fakeClone(t, grillRepo()))
			if err == nil || errors.Is(err, ErrAlreadyInstalled) || !strings.Contains(err.Error(), `"to-spec" already exists`) {
				t.Fatalf("expected a conflict error, got %v", err)
			}
			assertOnlyEntries(t, dir, "to-spec")
			assertOnlyEntries(t, filepath.Join(dir, "to-spec"), "app.db")
		})
	}
}

func TestInstallSkillsShInstallsCollection(t *testing.T) {
	skill := func(name string) string { return "---\nname: " + name + "\n---\nCall the Skill tool with \"extra\"." }
	repo := map[string]string{
		"template/SKILL.md":            skill("template"),
		"skills/code/pdf/SKILL.md":     skill("pdf"),
		"skills/csv/SKILL.md":          skill("csv"),
		"skills/old/extra/SKILL.md":    skill("extra"),
		".agents/skills/pdf/SKILL.md":  skill("PDF"),
		".claude/skills/solo/SKILL.md": skill("solo"),
	}
	for name, test := range map[string]struct {
		plugin    string
		drop      string
		installed string
	}{
		"plugin.json list":            {`{"skills":["./skills/csv","./skills/code/pdf/"]}`, "", "csv,pdf"},
		"plugin.json folder":          {`{"skills":["./skills/code"]}`, "", "pdf"},
		"plugin.json without skills":  {`{"name":"tools"}`, "", "csv,pdf,extra"},
		"no plugin.json":              {"", "", "csv,pdf,extra"},
		"no skills folder":            {"", "skills/", "PDF,template,solo"},
		"same skill listed twice":     {`{"skills":["./skills/csv","skills/csv","./.agents/skills/pdf","./skills/code/pdf"]}`, "", "csv,PDF"},
		"skills is not an array":      {`{"skills":"./skills/csv"}`, "", "csv,pdf,extra"},
		"plugin.json is not readable": {`{`, "", "csv,pdf,extra"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{}
			for path, content := range repo {
				if test.drop == "" || !strings.HasPrefix(path, test.drop) {
					files[path] = content
				}
			}
			if test.plugin != "" {
				files[".claude-plugin/plugin.json"] = test.plugin
			}
			dir := t.TempDir()
			result, err := InstallSkillsSh("acme/tools", dir, fakeClone(t, files))
			if err != nil {
				t.Fatal(err)
			}
			assertInstalled(t, result, dir, test.installed, "")
			if result.Path != dir {
				t.Errorf("unexpected path %s", result.Path)
			}
		})
	}
}

func TestInstallSkillsShRejectsUnsafeCollections(t *testing.T) {
	outside := t.TempDir()
	writeSkillFiles(t, outside, map[string]string{"secret/SKILL.md": "---\nname: secret\n---\n"})

	for name, test := range map[string]struct{ plugin, want string }{
		"parent path":           {`{"skills":["./skills/pdf","../../../secret"]}`, "unsafe skill path"},
		"absolute path":         {`{"skills":["` + outside + `/secret"]}`, "unsafe skill path"},
		"symlink to skill":      {`{"skills":["./skills/pdf","./skills/linked"]}`, "not a skill folder"},
		"symlink in the middle": {`{"skills":["./outside/secret"]}`, "not a skill folder"},
		"missing folder":        {`{"skills":["./skills/pdf","./skills/gone"]}`, "not a skill folder"},
		"nothing listed":        {`{"skills":[]}`, "no skills found"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			clone := fakeClone(t, map[string]string{"skills/pdf/SKILL.md": "# PDF", ".claude-plugin/plugin.json": test.plugin})
			_, err := InstallSkillsSh("acme/tools", dir, func(repositoryURL, folder string) error {
				return errors.Join(
					clone(repositoryURL, folder),
					os.Symlink(outside, filepath.Join(folder, "outside")),
					os.Symlink(filepath.Join(outside, "secret"), filepath.Join(folder, "skills", "linked")),
				)
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q error, got %v", test.want, err)
			}
			assertOnlyEntries(t, dir)
		})
	}

	dir := t.TempDir()
	if _, err := InstallSkillsSh("acme/tools", dir, fakeClone(t, map[string]string{"README.md": "x"})); err == nil || !strings.Contains(err.Error(), "no skills found") {
		t.Fatalf("expected an empty collection error, got %v", err)
	}
	assertOnlyEntries(t, dir)
}

func TestPlaceSkillsRollsBackOnFailure(t *testing.T) {
	staging, dir := t.TempDir(), t.TempDir()
	writeSkillFiles(t, staging, map[string]string{"a/SKILL.md": "new", "b/SKILL.md": "new"})
	writeSkillFiles(t, dir, map[string]string{"b/SKILL.md": "existing"})

	if _, err := placeSkills(dir, []skillSource{{"a", filepath.Join(staging, "a")}, {"b", filepath.Join(staging, "b")}}); err == nil {
		t.Fatal("expected an error")
	}
	assertOnlyEntries(t, dir, "b")
	if content, _ := os.ReadFile(filepath.Join(dir, "b", "SKILL.md")); string(content) != "existing" {
		t.Fatalf("existing skill changed: %q", content)
	}
}
