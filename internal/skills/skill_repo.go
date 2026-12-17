package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v2"
)

var (
	skillToolMention = regexp.MustCompile("(?i)\\bskill[`*]* tool\\b")
	quotedName       = regexp.MustCompile("\"([^\"`]+)\"|`([^\"`]+)`")
	parentLink       = regexp.MustCompile(`(?:^|[^\w./])((?:\./)?(?:\.\./)+[\w./-]*\w)`)
)

type repoSkill struct {
	dir  string
	name string
}

func (s repoSkill) source() skillSource {
	if safePathSegment.MatchString(s.name) {
		return skillSource{name: s.name, dir: s.dir}
	}
	return skillSource{name: filepath.Base(s.dir), dir: s.dir}
}

type skillRepo struct {
	dir    string
	skills []repoSkill
}

// Repositories often ship copies adapted for several agents, so the generic ones come first.
func scanSkillRepo(repoDir string) (*skillRepo, error) {
	repo := &skillRepo{dir: repoDir}
	err := filepath.WalkDir(repoDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Name() != "SKILL.md" || !entry.Type().IsRegular() {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var manifest struct {
			Name string `yaml:"name"`
		}
		if hasFrontmatter(content) {
			frontmatter, _ := extractFrontmatter(content)
			_ = yaml.Unmarshal(frontmatter, &manifest)
		}
		repo.skills = append(repo.skills, repoSkill{dir: filepath.Dir(path), name: hyphenate(manifest.Name)})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to scan repository: %w", err)
	}
	slices.SortStableFunc(repo.skills, func(a, b repoSkill) int {
		if byRank := skillLocationRank(repoDir, a.dir) - skillLocationRank(repoDir, b.dir); byRank != 0 {
			return byRank
		}
		return len(a.dir) - len(b.dir)
	})
	return repo, nil
}

func hyphenate(name string) string {
	return strings.Join(strings.Fields(name), "-")
}

func skillLocationRank(repoDir, dir string) int {
	for rank, location := range []string{"skills", filepath.Join(".agents", "skills")} {
		if isInside(filepath.Join(repoDir, location), dir) {
			return rank
		}
	}
	return 2
}

func isInside(parent, path string) bool {
	return strings.HasPrefix(path, parent+string(filepath.Separator))
}

// find matches by declared name first, as folder names may differ from it.
func (r *skillRepo) find(name string) (repoSkill, bool) {
	name = hyphenate(name)
	if name == "" {
		return repoSkill{}, false
	}
	for _, skill := range r.skills {
		if strings.EqualFold(skill.name, name) {
			return skill, true
		}
	}
	for _, skill := range r.skills {
		if strings.EqualFold(filepath.Base(skill.dir), name) {
			return skill, true
		}
	}
	return repoSkill{}, false
}

func (r *skillRepo) at(dir string) (repoSkill, bool) {
	for _, skill := range r.skills {
		if skill.dir == dir {
			return skill, true
		}
	}
	return repoSkill{}, false
}

func (r *skillRepo) atOrDirectlyUnder(dir string) []repoSkill {
	if skill, ok := r.at(dir); ok {
		return []repoSkill{skill}
	}
	return slices.DeleteFunc(slices.Clone(r.skills), func(skill repoSkill) bool {
		return filepath.Dir(skill.dir) != dir
	})
}

// containing never returns a skill placed at the repository root: every link to a
// shared file such as ../../README.md would otherwise pull in the whole repository.
func (r *skillRepo) containing(path string) (repoSkill, bool) {
	for ; isInside(r.dir, path); path = filepath.Dir(path) {
		if skill, ok := r.at(path); ok {
			return skill, true
		}
	}
	return repoSkill{}, false
}

// linked falls back to the folder name, because authors who keep skills in category
// folders write links for the installed layout, where all skills are siblings.
func (r *skillRepo) linked(skillDir, target string) (repoSkill, bool) {
	if skill, ok := r.containing(target); ok {
		return skill, true
	}
	relativePath, err := filepath.Rel(filepath.Dir(skillDir), target)
	if err != nil {
		return repoSkill{}, false
	}
	sibling, _, _ := strings.Cut(relativePath, string(filepath.Separator))
	return r.find(sibling)
}

func (r *skillRepo) withDependencies(name string) ([]skillSource, error) {
	requested, ok := r.find(name)
	if !ok {
		return nil, fmt.Errorf("skill %q no longer exists", name)
	}
	sources := []skillSource{{name: name, dir: requested.dir}}
	seen := map[string]bool{requested.dir: true}
	for i := 0; i < len(sources); i++ {
		dependencies, err := r.dependencies(sources[i].dir)
		if err != nil {
			return nil, fmt.Errorf("failed to read dependencies of skill %q: %w", sources[i].name, err)
		}
		for _, dependency := range dependencies {
			if !seen[dependency.dir] {
				seen[dependency.dir] = true
				sources = append(sources, dependency.source())
			}
		}
	}
	return sources, nil
}

func (r *skillRepo) dependencies(skillDir string) ([]repoSkill, error) {
	var found []repoSkill
	err := filepath.WalkDir(skillDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if _, nested := r.at(path); nested && path != skillDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !isMarkdownSkillFileName(entry.Name()) {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(content)) {
			if skillToolMention.MatchString(line) {
				for _, match := range quotedName.FindAllStringSubmatch(line, -1) {
					if skill, ok := r.find(match[1] + match[2]); ok {
						found = append(found, skill)
					}
				}
			}
			for _, match := range parentLink.FindAllStringSubmatch(line, -1) {
				if skill, ok := r.linked(skillDir, filepath.Join(filepath.Dir(path), filepath.FromSlash(match[1]))); ok {
					found = append(found, skill)
				}
			}
		}
		return nil
	})
	return found, err
}

func (r *skillRepo) collection() ([]skillSource, error) {
	selected, listed, err := r.pluginSkills()
	if err != nil {
		return nil, err
	}
	if !listed {
		selected = slices.DeleteFunc(slices.Clone(r.skills), func(skill repoSkill) bool {
			return skillLocationRank(r.dir, skill.dir) != 0
		})
		if len(selected) == 0 {
			selected = r.skills
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("no skills found")
	}
	sources := make([]skillSource, len(selected))
	for i, skill := range selected {
		sources[i] = skill.source()
	}
	return sources, nil
}

// pluginSkills matches against scanned skills only. The scan does not follow
// symlinks, so a listed path cannot lead outside the repository.
func (r *skillRepo) pluginSkills() (selected []repoSkill, listed bool, err error) {
	content, err := os.ReadFile(filepath.Join(r.dir, ".claude-plugin", "plugin.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to read plugin.json: %w", err)
	}
	var plugin struct {
		Skills []string `json:"skills"`
	}
	if json.Unmarshal(content, &plugin) != nil || plugin.Skills == nil {
		return nil, false, nil
	}
	for _, path := range plugin.Skills {
		if !filepath.IsLocal(filepath.FromSlash(path)) {
			return nil, true, fmt.Errorf("plugin.json lists an unsafe skill path %q", path)
		}
		skills := r.atOrDirectlyUnder(filepath.Join(r.dir, filepath.FromSlash(path)))
		if len(skills) == 0 {
			return nil, true, fmt.Errorf("plugin.json lists %q, which is not a skill folder in the repository", path)
		}
		selected = append(selected, skills...)
	}
	return selected, true, nil
}
