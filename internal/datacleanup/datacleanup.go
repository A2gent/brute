package datacleanup

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// activeWindow protects files that may still be written to.
const activeWindow = 10 * time.Minute

// PruneOlderThan deletes regular files under root whose modification time is older
// than maxAge, then removes directories left empty. root itself is never removed.
// A maxAge <= 0 disables cleanup. Returns the number of deleted files and bytes freed.
func PruneOlderThan(root string, maxAge time.Duration, now time.Time) (int, int64) {
	if root == "" || maxAge <= 0 {
		return 0, 0
	}
	cutoff := now.Add(-maxAge)
	var dirs []string
	deleted, freed := 0, int64(0)
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if info, err := d.Info(); path != root && err == nil && now.Sub(info.ModTime()) >= activeWindow {
				dirs = append(dirs, path)
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().After(cutoff) || now.Sub(info.ModTime()) < activeWindow {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return nil
		}
		deleted++
		freed += info.Size()
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i]) // fails harmlessly when the directory is not empty
	}
	return deleted, freed
}
