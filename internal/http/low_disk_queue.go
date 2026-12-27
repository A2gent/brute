package http

import (
	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

func (s *Server) sessionDiskLow(sess *session.Session) bool {
	return s.concurrencyState().diskLow(s.resolveSessionWorkDir(sess))
}

// sessionPausedByLowDisk skips children, whose parent already got the failure, and
// scheduled loops, which start a fresh session on their next tick.
func (s *Server) sessionPausedByLowDisk(sess *session.Session) bool {
	if marked, _ := sess.Metadata[agent.LowDiskPausedKey].(bool); !marked {
		return false
	}
	if sess.Status != session.StatusPaused || sessionArchivedAt(sess) != nil || slotInfoForSession(sess).child {
		return false
	}
	return sess.JobID == nil || s.sessionJobTriggerType(*sess.JobID) != jobTriggerSchedule
}

// resumeQueuesAfterLowDisk requeues sessions paused by a full disk and wakes queues that
// held their sessions back, once the disk has room again.
func (s *Server) resumeQueuesAfterLowDisk() {
	if s.sessionManager == nil {
		return
	}
	sessions, err := s.sessionManager.List()
	if err != nil {
		logging.Warn("Failed to list sessions paused by low disk space: %v", err)
		return
	}
	for _, sess := range sessions {
		if sess != nil && s.sessionPausedByLowDisk(sess) && !s.sessionDiskLow(sess) {
			s.resumeStoppedSession(sess.ID, s.sessionPausedByLowDisk, s.queueSessionInProject)
		}
	}
	if s.concurrencyState().lowDiskHeld.CompareAndSwap(true, false) {
		s.scheduleSessionQueueResume()
	}
}
