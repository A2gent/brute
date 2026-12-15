package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

type countingTool struct {
	name   string
	calls  *atomic.Int32
	output func(call int32) (string, bool)
}

func (t countingTool) Name() string                   { return t.name }
func (t countingTool) Description() string            { return t.name }
func (t countingTool) Schema() map[string]interface{} { return map[string]interface{}{"type": "object"} }
func (t countingTool) Execute(context.Context, json.RawMessage) (*tools.Result, error) {
	output, ok := t.output(t.calls.Add(1))
	if !ok {
		return &tools.Result{Success: false, Error: output}, nil
	}
	return &tools.Result{Success: true, Output: output}, nil
}

func repeatGuardLoop(t *testing.T, tool countingTool, turns [][]llm.ToolCall) (*session.Session, *MockLLM, *session.Manager) {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sm := session.NewManager(store)
	sess, err := sm.Create("test")
	if err != nil {
		t.Fatal(err)
	}
	sess.AddUserMessage("List the GDScript files")
	sess.SetStatus(session.StatusRunning)
	if err := sm.Save(sess); err != nil {
		t.Fatal(err)
	}
	mock := &MockLLM{Response: &llm.ChatResponse{Content: "Done"}}
	for _, calls := range turns {
		mock.Responses = append(mock.Responses, &llm.ChatResponse{ToolCalls: calls})
	}
	manager := tools.NewManager(t.TempDir())
	manager.Register(tool)
	ag := New(Config{MaxSteps: len(turns) + 2}, mock, manager, sm)
	if _, _, err := ag.Run(context.Background(), sess, ""); err != nil {
		t.Fatal(err)
	}
	return sess, mock, sm
}

func findFilesCall(id, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: "find_files", Input: args}
}

func toolResultsByID(sess *session.Session) map[string]session.ToolResult {
	results := map[string]session.ToolResult{}
	for _, message := range sess.Messages {
		for _, result := range message.ToolResults {
			results[result.ToolCallID] = result
		}
	}
	return results
}

func TestRepeatGuardIdenticalFindFilesShortCircuitsNudgesAndAsks(t *testing.T) {
	calls := &atomic.Int32{}
	tool := countingTool{name: "find_files", calls: calls, output: func(int32) (string, bool) { return "scripts/player.gd\nscripts/enemy.gd", true }}
	args := `{"pattern":"scripts/*.gd","page":1,"page_size":50}`
	reordered := `{ "page_size": 50, "page": 1, "pattern": "scripts/*.gd" }`
	turns := [][]llm.ToolCall{{findFilesCall("t0-a", args), findFilesCall("t0-b", reordered)}}
	for i := 1; i < 10; i++ {
		turns = append(turns, []llm.ToolCall{findFilesCall(fmt.Sprintf("t%d", i), args)})
	}
	sess, mock, sm := repeatGuardLoop(t, tool, turns)

	if sess.Status != session.StatusInputRequired || len(mock.CapturedRequests) != 7 {
		t.Fatalf("status=%s requests=%d", sess.Status, len(mock.CapturedRequests))
	}
	if calls.Load() != 7 {
		t.Fatalf("in-turn duplicate must not execute: executions=%d", calls.Load())
	}
	results := toolResultsByID(sess)
	if !strings.Contains(results["t0-a"].Content, "player.gd") {
		t.Fatalf("first call must return real output: %q", results["t0-a"].Content)
	}
	for _, id := range []string{"t0-b", "t1", "t2", "t6"} {
		if results[id].Content != repeatGuardResult || results[id].IsError || results[id].Metadata["duplicate_tool_call"] != true {
			t.Fatalf("%s not short-circuited: %+v", id, results[id])
		}
	}
	for i, request := range mock.CapturedRequests {
		if got := stallNudges(request); (i < 4 && got != 0) || (i >= 4 && got != 1) {
			t.Fatalf("request %d nudge count=%d", i, got)
		}
	}
	question, err := sm.GetPendingQuestion(sess.ID)
	if err != nil || question == nil || question.Question != repeatGuardQuestion {
		t.Fatalf("pending question=%+v err=%v", question, err)
	}
	if _, ok := sess.Metadata["stall_check_last_outcome"]; ok {
		t.Fatal("local guard must not depend on Jev")
	}
}

func TestRepeatGuardChangedReadResultIsReturned(t *testing.T) {
	calls := &atomic.Int32{}
	tool := countingTool{name: "read", calls: calls, output: func(call int32) (string, bool) { return fmt.Sprintf("version %d", call), true }}
	var turns [][]llm.ToolCall
	for i := 0; i < 5; i++ {
		turns = append(turns, []llm.ToolCall{{ID: fmt.Sprintf("r%d", i), Name: "read", Input: `{"path":"main.gd"}`}})
	}
	sess, mock, _ := repeatGuardLoop(t, tool, turns)
	if sess.Status != session.StatusCompleted || calls.Load() != 5 {
		t.Fatalf("status=%s executions=%d", sess.Status, calls.Load())
	}
	for id, result := range toolResultsByID(sess) {
		if result.Content == repeatGuardResult {
			t.Fatalf("%s changed result was short-circuited", id)
		}
	}
	for _, request := range mock.CapturedRequests {
		if stallNudges(request) != 0 {
			t.Fatal("changing reads must not be nudged")
		}
	}
}

func TestRepeatGuardIgnoresPollingToolsAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		success bool
	}{
		{name: "wait_for_agent", success: true},
		{name: "grep", success: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &atomic.Int32{}
			tool := countingTool{name: tc.name, calls: calls, output: func(int32) (string, bool) { return "still running", tc.success }}
			var turns [][]llm.ToolCall
			for i := 0; i < 8; i++ {
				turns = append(turns, []llm.ToolCall{{ID: fmt.Sprintf("c%d", i), Name: tc.name, Input: `{"job_id":"42"}`}})
			}
			sess, mock, _ := repeatGuardLoop(t, tool, turns)
			if sess.Status != session.StatusCompleted || calls.Load() != 8 {
				t.Fatalf("status=%s executions=%d", sess.Status, calls.Load())
			}
			for _, request := range mock.CapturedRequests {
				if stallNudges(request) != 0 {
					t.Fatal("unexpected nudge")
				}
			}
		})
	}
}

func TestRepeatGuardProgressResetsStreak(t *testing.T) {
	calls := &atomic.Int32{}
	tool := countingTool{name: "grep", calls: calls, output: func(int32) (string, bool) { return "hit", true }}
	var turns [][]llm.ToolCall
	for i := 0; i < 8; i++ {
		args := `{"pattern":"x"}`
		if i%3 == 2 {
			args = fmt.Sprintf(`{"pattern":"new-%d"}`, i)
		}
		turns = append(turns, []llm.ToolCall{{ID: fmt.Sprintf("g%d", i), Name: "grep", Input: args}})
	}
	sess, mock, _ := repeatGuardLoop(t, tool, turns)
	if sess.Status != session.StatusCompleted {
		t.Fatalf("status=%s", sess.Status)
	}
	for _, request := range mock.CapturedRequests {
		if stallNudges(request) != 0 {
			t.Fatal("interleaved new work must reset the streak")
		}
	}
}
