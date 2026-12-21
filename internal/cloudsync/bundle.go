// Package cloudsync packs local prompts, agents and skills into portable
// bundles and decides which side changed since the last sync.
package cloudsync

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	MaxRawBytes    = 20 << 20
	MaxPackedBytes = 9 << 20
	maxFiles       = 5000
)

var ErrTooLarge = fmt.Errorf("larger than %d MB", MaxRawBytes>>20)

type File struct {
	Data       []byte
	Executable bool
}

// Files maps slash-separated relative paths to contents.
type Files map[string]File

func (f Files) Size() int64 {
	var size int64
	for _, file := range f {
		size += int64(len(file.Data))
	}
	return size
}

func (f Files) paths() []string {
	paths := make([]string, 0, len(f))
	for name := range f {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	return paths
}

// Hash identifies the contents regardless of compression and file mode, which
// Windows cannot store.
func (f Files) Hash() string {
	sum := sha256.New()
	for _, name := range f.paths() {
		content := sha256.Sum256(f[name].Data)
		fmt.Fprintf(sum, "%q %x\n", name, content)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// WHY: dot entries hold credentials (.env) and tool state (.git), and must
// neither leave this machine nor be planted on it by a downloaded bundle.
func ignored(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "__pycache__" || strings.HasSuffix(name, ".pyc")
}

// ReadDir loads regular files below root except the given top-level names. On
// ErrTooLarge it still returns the total size.
func ReadDir(root string, skipTop ...string) (Files, int64, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, 0, err
	}
	var size int64
	paths := []string{}
	err = filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, current)
		if err != nil || rel == "." {
			return err
		}
		skip := ignored(entry.Name())
		for _, name := range skipTop {
			skip = skip || rel == name
		}
		if skip && entry.IsDir() {
			return filepath.SkipDir
		}
		if skip || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if size > MaxRawBytes || len(paths) > maxFiles {
		return nil, size, ErrTooLarge
	}
	files := make(Files, len(paths))
	for _, rel := range paths {
		file, err := ReadFile(filepath.Join(root, rel))
		if err != nil {
			return nil, 0, err
		}
		files[filepath.ToSlash(rel)] = file
	}
	return files, files.Size(), nil
}

func ReadFile(name string) (File, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return File{}, err
	}
	info, err := os.Stat(name)
	if err != nil {
		return File{}, err
	}
	return File{Data: data, Executable: info.Mode()&0o111 != 0}, nil
}

func Pack(files Files) ([]byte, error) {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for _, name := range files.paths() {
		file := files[name]
		mode := int64(0o644)
		if file.Executable {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(file.Data))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(file.Data); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func Unpack(raw []byte) (Files, error) {
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid bundle: %w", err)
	}
	limited := &io.LimitedReader{R: gz, N: MaxRawBytes + maxFiles*1024}
	tr := tar.NewReader(limited)
	files := Files{}
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, fmt.Errorf("invalid bundle: %w", err)
		}
		if header.Typeflag != tar.TypeReg || !safePath(header.Name) || len(files) >= maxFiles {
			return nil, fmt.Errorf("invalid bundle entry %q", header.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("invalid bundle: %w", err)
		}
		files[header.Name] = File{Data: data, Executable: header.Mode&0o111 != 0}
	}
}

func safePath(name string) bool {
	if !fs.ValidPath(name) || !filepath.IsLocal(filepath.FromSlash(name)) || strings.Contains(name, `\`) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if ignored(part) {
			return false
		}
	}
	return true
}

// Replace turns the current files below root into next. Files that are not part
// of current (ignored or unrelated ones) stay untouched.
func Replace(dir string, current, next Files) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range current.paths() {
		if _, keep := next[name]; keep {
			continue
		}
		if err := root.Remove(filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, name := range next.paths() {
		target := filepath.FromSlash(name)
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(filepath.FromSlash(parent), 0o755); err != nil {
				return err
			}
		}
		mode := os.FileMode(0o644)
		if next[name].Executable {
			mode = 0o755
		}
		if err := root.WriteFile(target, next[name].Data, mode); err != nil {
			return err
		}
		if err := root.Chmod(target, mode); err != nil {
			return err
		}
	}
	return nil
}
