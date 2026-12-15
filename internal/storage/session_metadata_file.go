package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
)

// ReadSessionMetadataFile reads one session's metadata from another Brute
// process' database without writing to it.
func ReadSessionMetadataFile(ctx context.Context, dbPath, sessionID string) (map[string]interface{}, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	mode := "&mode=ro"
	// WHY: a cleanly stopped process leaves no WAL, and SQLite cannot open a
	// WAL-mode database read-only without it unless the file is immutable.
	if _, err := os.Stat(dbPath + "-wal"); os.IsNotExist(err) {
		mode += "&immutable=1"
	}
	db, err := sql.Open("sqlite", sqliteDSN(dbPath)+mode)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var raw string
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(metadata, '{}') FROM sessions WHERE id = ?", sessionID).Scan(&raw); err != nil {
		return nil, err
	}
	var metadata map[string]interface{}
	err = json.Unmarshal([]byte(raw), &metadata)
	return metadata, err
}
