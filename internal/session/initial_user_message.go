package session

import (
	"strings"

	"github.com/A2gent/brute/internal/storage"
)

const (
	TransitionContinuationPrompt   = "Continue the task from the summary; do not repeat completed tools."
	TransitionEarlierImagesMessage = "Original images attached earlier in this conversation."
)

func (s *Session) InitialUserMessage() *Message {
	for i := range s.Messages {
		if isInitialUserMessage(s.Messages[i]) {
			return &s.Messages[i]
		}
	}
	return nil
}

func (m *Manager) InitialUserMessage(sess *Session) (*Message, error) {
	if !sess.messagesPartial {
		return sess.InitialUserMessage(), nil
	}
	store, ok := m.store.(interface {
		FindFirstUserMessage(string, func(storage.Message) bool) (*storage.Message, error)
	})
	if !ok {
		full, err := m.Get(sess.ID)
		if err != nil {
			return nil, err
		}
		return full.InitialUserMessage(), nil
	}
	row, err := store.FindFirstUserMessage(sess.ID, func(row storage.Message) bool {
		return isInitialUserMessage(FromStorage(&storage.Session{Messages: []storage.Message{row}}).Messages[0])
	})
	if err != nil || row == nil {
		return nil, err
	}
	return &m.fromStorage(&storage.Session{ID: sess.ID, Messages: []storage.Message{*row}}).Messages[0], nil
}

func isInitialUserMessage(msg Message) bool {
	if msg.Role != "user" || (strings.TrimSpace(msg.Content) == "" && len(msg.Images) == 0) {
		return false
	}
	if msg.Content == TransitionContinuationPrompt || msg.Content == TransitionEarlierImagesMessage {
		return false
	}
	for _, key := range []string{"internal_handoff", "synthetic_continuation", "injected_during_run"} {
		switch value := msg.Metadata[key].(type) {
		case bool:
			if value {
				return false
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(value), "true") {
				return false
			}
		}
	}
	return msg.Metadata["internal_handoff_kind"] != "subagent_delegation"
}
