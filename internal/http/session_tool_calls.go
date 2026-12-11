package http

import "github.com/A2gent/brute/internal/session"

type liveToolCallCount struct {
	direct bool
	ids    map[string]struct{}
}

func sessionCountsToolCalls(status session.Status) bool {
	return status == session.StatusRunning || status == session.StatusWaitingExternal
}

func (s *Server) sessionToolCallCount(sess *session.Session) int {
	if !sessionCountsToolCalls(sess.Status) {
		return 0
	}
	s.sessionEventsMu.Lock()
	live := 0
	if counter := s.liveToolCalls[sess.ID]; counter != nil {
		live = len(counter.ids)
	}
	s.sessionEventsMu.Unlock()
	return sess.ToolCallTotal() + live
}

func (s *Server) beginDirectAgentToolCalls(sessionID string) func() {
	s.sessionEventsMu.Lock()
	if s.liveToolCalls == nil {
		s.liveToolCalls = make(map[string]*liveToolCallCount)
	}
	s.liveToolCalls[sessionID] = &liveToolCallCount{direct: true, ids: map[string]struct{}{}}
	s.sessionEventsMu.Unlock()
	return func() {
		s.sessionEventsMu.Lock()
		delete(s.liveToolCalls, sessionID)
		s.sessionEventsMu.Unlock()
	}
}

func (s *Server) trackLiveToolCalls(sessionID string, event ChatStreamEvent) bool {
	counter := s.liveToolCalls[sessionID]
	direct := counter != nil && counter.direct
	var ids []string
	switch event.Type {
	case "tool_started":
		if event.RuntimeTool != nil {
			ids = append(ids, event.TurnID+"/"+event.RuntimeTool.ID)
		}
	case "tool_executing":
		if direct {
			for _, call := range event.ToolCalls {
				ids = append(ids, call.ID)
			}
		}
	}
	if !direct {
		switch event.Type {
		case "tool_executing", "step_completed", "done", "error":
			if counter == nil {
				return false
			}
			delete(s.liveToolCalls, sessionID)
			return len(counter.ids) > 0
		}
	}
	changed := false
	for _, id := range ids {
		if counter == nil {
			if s.liveToolCalls == nil {
				s.liveToolCalls = make(map[string]*liveToolCallCount)
			}
			counter = &liveToolCallCount{ids: map[string]struct{}{}}
			s.liveToolCalls[sessionID] = counter
		}
		if _, seen := counter.ids[id]; !seen {
			counter.ids[id] = struct{}{}
			changed = true
		}
	}
	return changed
}
