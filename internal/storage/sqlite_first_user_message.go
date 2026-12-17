package storage

import (
	"database/sql"
	"encoding/json"
)

func (s *SQLiteStore) FindFirstUserMessage(sessionID string, match func(Message) bool) (*Message, error) {
	rows, err := s.sessionReader().Query(`SELECT id, role, content, metadata, timestamp FROM messages WHERE session_id = ? AND role = 'user' ORDER BY timestamp, rowid`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var msg Message
		var metadata sql.NullString
		if err := rows.Scan(&msg.ID, &msg.Role, &msg.Content, &metadata, &msg.Timestamp); err != nil {
			return nil, err
		}
		if metadata.Valid && metadata.String != "" {
			_ = json.Unmarshal([]byte(metadata.String), &msg.Metadata)
		}
		if match(msg) {
			return &msg, nil
		}
	}
	return nil, rows.Err()
}
