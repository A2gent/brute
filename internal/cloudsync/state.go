package cloudsync

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	StateSynced       = "synced"
	StateLocalOnly    = "local_only"
	StateCloudOnly    = "cloud_only"
	StateLocalChanged = "local_changed"
	StateCloudChanged = "cloud_changed"
	StateConflict     = "conflict"
	StateTooLarge     = "too_large"
)

// Compare derives the state from the local hash, the cloud hash and the hash
// both sides had after the last sync. An empty hash means the side is missing.
func Compare(local, cloud, base string) string {
	switch {
	case local == cloud:
		return StateSynced
	case cloud == "":
		return StateLocalOnly
	case local == "":
		return StateCloudOnly
	case base == cloud:
		return StateLocalChanged
	case base == local:
		return StateCloudChanged
	default:
		return StateConflict
	}
}

// Bases stores the last synced hashes per cloud account.
type Bases struct {
	path    string
	account string
	all     map[string]map[string]string
}

func LoadBases(path, account string) (*Bases, error) {
	bases := &Bases{path: path, account: account, all: map[string]map[string]string{}}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &bases.all); err != nil {
			return nil, err
		}
	}
	if bases.all[account] == nil {
		bases.all[account] = map[string]string{}
	}
	return bases, nil
}

func (b *Bases) Get(kind, key string) string { return b.all[b.account][kind+":"+key] }

// Set remembers the synced hash; an empty hash forgets the item.
func (b *Bases) Set(kind, key, hash string) error {
	items, id := b.all[b.account], kind+":"+key
	if items[id] == hash {
		return nil
	}
	if hash == "" {
		delete(items, id)
	} else {
		items[id] = hash
	}
	raw, err := json.MarshalIndent(b.all, "", "  ")
	if err != nil {
		return err
	}
	temp := b.path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(b.path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(temp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, b.path)
}
