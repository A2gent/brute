package http

import (
	"testing"

	"github.com/A2gent/brute/internal/session"
)

func TestSessionToolCallCountAddsLiveRuntimeTools(t *testing.T) {
	s := &Server{}
	sess := &session.Session{ID: "s1", Status: session.StatusRunning, Messages: []session.Message{
		{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "a"}}},
		{Role: "assistant", Metadata: map[string]interface{}{"runtime_tools": map[string]map[string]interface{}{"x": {}}}},
	}}
	runtimeTool := func(id string) ChatStreamEvent {
		return ChatStreamEvent{Type: "tool_started", TurnID: "turn", RuntimeTool: &StreamRuntimeToolEvent{ID: id}}
	}

	s.publishSessionEvent("s1", runtimeTool("r1"))
	s.publishSessionEvent("s1", runtimeTool("r1"))
	s.publishSessionEvent("s1", runtimeTool("r2"))
	if got := s.sessionToolCallCount(sess); got != 4 {
		t.Fatalf("live count = %d, want 4", got)
	}

	s.publishSessionEvent("s1", ChatStreamEvent{Type: "step_completed"})
	if got := s.sessionToolCallCount(sess); got != 2 {
		t.Fatalf("count after persistence barrier = %d, want 2", got)
	}

	sess.Status = session.StatusCompleted
	if got := s.sessionToolCallCount(sess); got != 0 {
		t.Fatalf("finished session count = %d, want 0", got)
	}
}

func TestDirectAgentToolCallsSurviveChildBarriersUntilRunEnds(t *testing.T) {
	s := &Server{}
	sess := &session.Session{ID: "parent", Status: session.StatusRunning}
	end := s.beginDirectAgentToolCalls("parent")

	s.publishSessionEvent("parent", ChatStreamEvent{Type: "tool_executing", ToolCalls: []StreamToolCallEvent{{ID: "a"}, {ID: "b"}}})
	s.publishSessionEvent("parent", ChatStreamEvent{Type: "step_completed"})
	s.publishSessionEvent("parent", ChatStreamEvent{Type: "tool_started", TurnID: "t", RuntimeTool: &StreamRuntimeToolEvent{ID: "c"}})
	if got := s.sessionToolCallCount(sess); got != 3 {
		t.Fatalf("direct live count = %d, want 3", got)
	}

	end()
	if got := s.sessionToolCallCount(sess); got != 0 {
		t.Fatalf("count after run end = %d, want 0", got)
	}
}
