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
	"strings"
	"time"
)

const (
	ProviderSkillsSh = "skills.sh"
	ProviderClawhub  = "clawhub"

	skillsShMaxResponseBytes = 8 << 20
)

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
		if segments, err := parseSkillsShID(skill.ID()); err == nil && len(segments) == 3 {
			installable = append(installable, skill)
		}
	}
	return installable, nil
}

// InstallSkillsSh copies skills from their GitHub repository. The skills.sh download API
// is not used because it silently drops binary files and truncates large skills.
func InstallSkillsSh(id, targetDir string, clone func(repositoryURL, folder string) error) (InstallResult, error) {
	segments, err := parseSkillsShID(id)
	if err != nil {
		return InstallResult{}, err
	}
	repository, skillID := segments[0]+"/"+segments[1], ""
	if len(segments) == 3 {
		skillID = segments[2]
		if _, err := isSkillInstalled(targetDir, skillID); err != nil {
			return InstallResult{}, err
		}
	}

	result, err := installSkills(targetDir, func(sourceDir string) ([]skillSource, error) {
		repoDir := filepath.Join(sourceDir, segments[1])
		if err := clone("https://github.com/"+repository, repoDir); err != nil {
			return nil, fmt.Errorf("github.com/%s is unavailable: %w", repository, err)
		}
		if err := os.RemoveAll(filepath.Join(repoDir, ".git")); err != nil {
			return nil, fmt.Errorf("failed to clean up repository: %w", err)
		}
		repo, err := scanSkillRepo(repoDir)
		if err != nil {
			return nil, err
		}
		var sources []skillSource
		if skillID == "" {
			sources, err = repo.collection()
		} else {
			sources, err = repo.withDependencies(skillID)
		}
		if err != nil {
			return nil, fmt.Errorf("github.com/%s: %w", repository, err)
		}
		for _, source := range sources {
			if err := rejectLFSPointers(source.dir); err != nil {
				return nil, err
			}
		}
		return sources, nil
	})
	result.Path = filepath.Join(targetDir, skillID)
	return result, err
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

// parseSkillsShID splits owner/repo/skill or owner/repo. GitHub owners have no dots,
// unlike the plain domains that skills.sh also uses as a source.
func parseSkillsShID(id string) ([]string, error) {
	segments := strings.Split(id, "/")
	if len(segments) != 2 && len(segments) != 3 {
		return nil, fmt.Errorf("invalid skills.sh skill id %q, expected owner/repo/skill or owner/repo", id)
	}
	for i, segment := range segments {
		if !safePathSegment.MatchString(segment) || (i == 0 && strings.Contains(segment, ".")) {
			return nil, fmt.Errorf("invalid skills.sh skill id %q", id)
		}
	}
	return segments, nil
}
