package skills

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var safePathSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

var ErrAlreadyInstalled = errors.New("already installed")

type InstalledSkill struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type InstallResult struct {
	Path      string
	Installed []InstalledSkill
	Skipped   []string
}

type skillSource struct {
	name string
	dir  string
}

func installSkills(targetDir string, fetch func(sourceDir string) ([]skillSource, error)) (InstallResult, error) {
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return InstallResult{}, fmt.Errorf("failed to create skills folder: %w", err)
	}
	stagingDir, err := os.MkdirTemp(targetDir, ".skill-install-")
	if err != nil {
		return InstallResult{}, fmt.Errorf("failed to create staging directory: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	sources, err := fetch(filepath.Join(stagingDir, "source"))
	if err != nil {
		return InstallResult{}, err
	}
	missing, skipped, err := splitInstalled(targetDir, sources)
	if err != nil {
		return InstallResult{}, err
	}
	if len(missing) == 0 {
		return InstallResult{}, ErrAlreadyInstalled
	}

	// Copied rather than moved, because one skill folder may contain another.
	for i, source := range missing {
		readyDir := filepath.Join(stagingDir, "ready", source.name)
		if err := os.CopyFS(readyDir, os.DirFS(source.dir)); err != nil {
			return InstallResult{}, fmt.Errorf("failed to prepare skill %q: %w", source.name, err)
		}
		missing[i].dir = readyDir
	}
	installed, err := placeSkills(targetDir, missing)
	if err != nil {
		return InstallResult{}, err
	}
	return InstallResult{Installed: installed, Skipped: skipped}, nil
}

func splitInstalled(targetDir string, sources []skillSource) (missing []skillSource, skipped []string, err error) {
	skipped = []string{}
	seen := map[string]bool{}
	for _, source := range sources {
		key := strings.ToLower(source.name)
		if seen[key] {
			continue
		}
		seen[key] = true
		installed, err := isSkillInstalled(targetDir, source.name)
		if err != nil {
			return nil, nil, err
		}
		if installed {
			skipped = append(skipped, source.name)
		} else {
			missing = append(missing, source)
		}
	}
	return missing, skipped, nil
}

// isSkillInstalled fails for an existing entry that is not a skill, because the
// skills folder may also hold unrelated data that must never be touched.
func isSkillInstalled(targetDir, name string) (bool, error) {
	if !safePathSegment.MatchString(name) || !filepath.IsLocal(name) {
		return false, fmt.Errorf("invalid skill name %q", name)
	}
	skillDir := filepath.Join(targetDir, name)
	if _, err := os.Lstat(skillDir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("failed to check skill directory: %w", err)
	}
	entries, _ := os.ReadDir(skillDir)
	for _, entry := range entries {
		if isSkillManifestFileName(entry.Name()) && !entry.IsDir() {
			return true, nil
		}
	}
	return false, fmt.Errorf("%q already exists in the skills folder but has no SKILL.md, so it was left untouched", name)
}

func placeSkills(targetDir string, sources []skillSource) ([]InstalledSkill, error) {
	placed := make([]InstalledSkill, 0, len(sources))
	for _, source := range sources {
		path := filepath.Join(targetDir, source.name)
		if err := os.Rename(source.dir, path); err != nil {
			for _, skill := range placed {
				err = errors.Join(err, os.RemoveAll(skill.Path))
			}
			return nil, fmt.Errorf("failed to move skill %q into place: %w", source.name, err)
		}
		placed = append(placed, InstalledSkill{Name: source.name, Path: path})
	}
	return placed, nil
}

func extractSkillArchive(archive []byte, destination string) error {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return fmt.Errorf("failed to open ZIP: %w", err)
	}

	hasManifest := false
	for _, file := range reader.File {
		name := filepath.FromSlash(file.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("skill archive contains an unsafe path %q", file.Name)
		}
		path := filepath.Join(destination, name)
		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(path, 0755); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}
			continue
		}
		if err := extractArchiveFile(file, path); err != nil {
			return fmt.Errorf("failed to extract %q: %w", file.Name, err)
		}
		hasManifest = hasManifest || isSkillManifestFileName(filepath.Clean(name))
	}
	if !hasManifest {
		return errors.New("skill archive has no SKILL.md")
	}
	return nil
}

func extractArchiveFile(file *zip.File, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	source, err := file.Open()
	if err != nil {
		return err
	}
	defer source.Close()

	executable := file.Mode().Perm() & 0111
	target, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644|executable)
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		target.Close()
		return err
	}
	return target.Close()
}
