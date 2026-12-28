package http

import "github.com/A2gent/brute/internal/session"

const sessionBeingMovedReason = "the session is being moved to another device"

func (s *Server) beginSessionMove(id string) func() {
	s.sessionMoveMu.Lock()
	defer s.sessionMoveMu.Unlock()
	if s.movingSessions == nil {
		s.movingSessions = map[string]bool{}
	}
	s.movingSessions[id] = true
	return func() {
		s.sessionMoveMu.Lock()
		defer s.sessionMoveMu.Unlock()
		delete(s.movingSessions, id)
	}
}

func (s *Server) writeUnlessMoved(id string, write func() error) (blockReason string, err error) {
	s.sessionMoveMu.RLock()
	defer s.sessionMoveMu.RUnlock()
	if s.movingSessions[id] {
		return sessionBeingMovedReason, nil
	}
	if sess, err := s.sessionManager.Get(id); err == nil && sessionMovedToDevice(sess) {
		return movedSessionReason(sess), nil
	}
	return "", write()
}

func movedSessionReason(sess *session.Session) string {
	return "The session was moved to " + metadataString(sess.Metadata["moved_to_device_name"]) + "; continue it there"
}
