package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v2"
)

const (
	ProviderSkillsSh = "skills.sh"
	ProviderClawhub  = "clawhub"

	skillsShMaxResponseBytes = 8 << 20
)

var skillsShSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

type SkillsShSkill struct {
	Source   string `json:"source"`
	SkillID  string `json:"skillId"`
	Name     string `json:"name"`
	Installs int    `json:"installs"`
}

func (s SkillsShSkill) ID() string {
	return s.Source + "/" + s.SkillID
}

type SkillsShClient struct {
	baseURL    string
	httpClient *http.Client
}

func NewSkillsShClient(baseURL string) *SkillsShClient {
	if baseURL == "" {
		baseURL = "https://skills.sh"
	}
	return &SkillsShClient{baseURL: baseURL, httpClient: &http.Client{Timeout: 30 * time.Second}}
}

func (c *SkillsShClient) Search(query string, limit int) ([]SkillsShSkill, error) {
	params := url.Values{"q": {query}, "limit": {fmt.Sprint(limit)}}
	return c.fetchSkills("/api/search?"+params.Encode(), limit)
}

func (c *SkillsShClient) List(sort string, limit int) ([]SkillsShSkill, error) {
	view := "all-time"
	if sort == "trending" {
		view = "trending"
	}
	return c.fetchSkills("/api/skills/"+view+"/0", limit)
}

func (c *SkillsShClient) fetchSkills(path string, limit int) ([]SkillsShSkill, error) {
	var response struct {
		Skills []SkillsShSkill `json:"skills"`
	}
	if err := c.getJSON(path, &response); err != nil {
		return nil, err
	}

	// skills.sh also lists skills hosted on plain domains (source without owner/repo),
	// which have no GitHub repository to install from.
	installable := make([]SkillsShSkill, 0, limit)
	for _, skill := range response.Skills {
		if len(installable) == limit {
			break
		}
		if _, err := parseSkillsShID(skill.ID()); err == nil {
			installable = append(installable, skill)
		}
	}
	return installable, nil
}

// InstallSkillsSh copies a skill from its GitHub repository. The skills.sh download API
// is not used because it silently drops binary files and truncates large skills.
func InstallSkillsSh(id, targetDir string, clone func(repositoryURL, folder string) error) (string, error) {
	segments, err := parseSkillsShID(id)
	if err != nil {
		return "", err
	}
	repository, skillID := segments[0]+"/"+segments[1], segments[2]

	// The skills folder may also hold unrelated data, so never write into an existing directory.
	skillDir := filepath.Join(targetDir, skillID)
	if _, err := os.Lstat(skillDir); err == nil {
		return "", fmt.Errorf("%q already exists in the skills folder, delete it first", skillID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("failed to check skill directory: %w", err)
	}

	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create skills folder: %w", err)
	}
	stagingDir, err := os.MkdirTemp(targetDir, ".skill-install-")
	if err != nil {
		return "", fmt.Errorf("failed to create staging directory: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	repoDir := filepath.Join(stagingDir, "repo")
	if err := clone("https://github.com/"+repository, repoDir); err != nil {
		return "", fmt.Errorf("github.com/%s is unavailable: %w", repository, err)
	}
	if err := os.RemoveAll(filepath.Join(repoDir, ".git")); err != nil {
		return "", fmt.Errorf("failed to clean up repository: %w", err)
	}
	sourceDir, err := findSkillDir(repoDir, skillID)
	if err != nil {
		return "", err
	}
	if sourceDir == "" {
		return "", fmt.Errorf("skill %q no longer exists in github.com/%s", skillID, repository)
	}
	if err := rejectLFSPointers(sourceDir); err != nil {
		return "", err
	}
	if err := os.Rename(sourceDir, skillDir); err != nil {
		return "", fmt.Errorf("failed to move skill into place: %w", err)
	}
	return skillDir, nil
}

// findSkillDir matches by declared name first, as folder names may differ from it.
// Repositories often ship copies adapted for several agents, so the generic ones win.
func findSkillDir(repoDir, skillID string) (string, error) {
	var byName, byFolder string
	better := func(dir, current string) bool {
		if current == "" {
			return true
		}
		rank, currentRank := skillLocationRank(repoDir, dir), skillLocationRank(repoDir, current)
		return rank < currentRank || (rank == currentRank && len(dir) < len(current))
	}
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

		dir := filepath.Dir(path)
		if strings.EqualFold(strings.Join(strings.Fields(manifest.Name), "-"), skillID) && better(dir, byName) {
			byName = dir
		}
		if strings.EqualFold(filepath.Base(dir), skillID) && better(dir, byFolder) {
			byFolder = dir
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("failed to scan repository: %w", err)
	}
	if byName != "" {
		return byName, nil
	}
	return byFolder, nil
}

func skillLocationRank(repoDir, dir string) int {
	for rank, location := range []string{"skills", filepath.Join(".agents", "skills")} {
		if strings.HasPrefix(dir, filepath.Join(repoDir, location)+string(filepath.Separator)) {
			return rank
		}
	}
	return 2
}

// Without git-lfs a clone holds small text pointers instead of the real files.
func rejectLFSPointers(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || !entry.Type().IsRegular() {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil || info.Size() > 1024 {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasPrefix(string(content), "version https://git-lfs.github.com/spec/v1") {
			return fmt.Errorf("skill file %q is stored in Git LFS, install git-lfs and try again", entry.Name())
		}
		return nil
	})
}

func (c *SkillsShClient) getJSON(path string, target any) error {
	resp, err := c.httpClient.Get(c.baseURL + path)
	if err != nil {
		return fmt.Errorf("skills.sh request failed: %w", err)
	}
	defer resp.Body.Close()

	body := io.LimitReader(resp.Body, skillsShMaxResponseBytes)
	if resp.StatusCode == http.StatusTooManyRequests {
		return errors.New("skills.sh rate limit exceeded, please wait a moment and try again")
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(body).Decode(&failure)
		return fmt.Errorf("skills.sh returned status %d: %s", resp.StatusCode, failure.Error)
	}
	if err := json.NewDecoder(body).Decode(target); err != nil {
		return fmt.Errorf("failed to decode skills.sh response: %w", err)
	}
	return nil
}

func parseSkillsShID(id string) ([]string, error) {
	segments := strings.Split(id, "/")
	if len(segments) != 3 {
		return nil, fmt.Errorf("invalid skills.sh skill id %q, expected owner/repo/skill", id)
	}
	for _, segment := range segments {
		if !skillsShSegment.MatchString(segment) {
			return nil, fmt.Errorf("invalid skills.sh skill id %q", id)
		}
	}
	return segments, nil
}
