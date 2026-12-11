package storage

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSessionToolCallCountForInProgressSessions(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	messages := func(prefix string) []Message {
		return []Message{
			{ID: prefix + "-user", Role: "user", Content: "go", Timestamp: now},
			{ID: prefix + "-call", Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"a"},{"id":"b"}]`), Timestamp: now.Add(time.Second)},
			{ID: prefix + "-result", Role: "tool", ToolResults: json.RawMessage(`[{"tool_call_id":"a"},{"tool_call_id":"b"}]`), Timestamp: now.Add(2 * time.Second)},
			{ID: prefix + "-cli", Role: "assistant", Content: "done", Metadata: map[string]interface{}{"runtime_tools": map[string]interface{}{"t1": map[string]interface{}{}, "t2": map[string]interface{}{}, "t3": map[string]interface{}{}}}, Timestamp: now.Add(3 * time.Second)},
		}
	}
	for _, row := range []*Session{
		{ID: "running", AgentID: "build", Status: "running", Messages: messages("running"), CreatedAt: now, UpdatedAt: now},
		{ID: "completed", AgentID: "build", Status: "completed", Messages: messages("completed"), CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.SaveSession(row); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := store.ListSessionsForDisplay("")
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.ID] = row.ToolCallCount
	}
	if counts["running"] != 5 || counts["completed"] != 0 {
		t.Fatalf("unexpected list counts: %#v", counts)
	}
	detail, err := store.GetSessionForDisplay("running", false)
	if err != nil {
		t.Fatal(err)
	}
	if detail.ToolCallCount != 5 {
		t.Fatalf("detail count = %d, want 5", detail.ToolCallCount)
	}
}
