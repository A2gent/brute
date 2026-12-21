package storage

import (
	"encoding/json"
	"testing"
	"time"
)

func TestListLatencySamplesReadsRunsAndTools(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().Truncate(time.Second)
	usage := map[string]interface{}{"input_tokens": 1000, "cached_input_tokens": 800, "output_tokens": 50}
	cli := &Session{ID: "cli", AgentID: "build", Status: "running", CreatedAt: now, UpdatedAt: now, Messages: []Message{
		{ID: "old", Role: "assistant", Timestamp: now.Add(-72 * time.Hour), Metadata: map[string]interface{}{
			"llm_provider": "anthropic", "llm_duration_ms": 5, "llm_usage": usage,
		}},
		{ID: "run", Role: "assistant", Timestamp: now, Metadata: map[string]interface{}{
			"llm_provider": "anthropic", "llm_model": "opus", "llm_duration_ms": 60000, "llm_ttft_ms": 900,
			"llm_started_at": now.Add(-time.Minute).UTC().Format(time.RFC3339Nano),
			"llm_usage":      usage,
			"runtime_cost":   map[string]interface{}{"duration_api_ms": 40000, "num_turns": 4},
			"runtime_tools": map[string]interface{}{
				"toolu_1": map[string]interface{}{"name": "Bash", "duration_ms": 1200, "started_at": now.Add(-30 * time.Second).UTC().Format(time.RFC3339Nano)},
				"toolu_2": map[string]interface{}{"name": "Read", "duration_ms": 8, "is_error": true},
				"toolu_3": map[string]interface{}{"name": "Untimed"},
			},
		}},
	}}
	native := &Session{ID: "native", AgentID: "build", Status: "running", CreatedAt: now, UpdatedAt: now, Messages: []Message{
		{ID: "call", Role: "assistant", Timestamp: now, ToolCalls: json.RawMessage(`[{"id":"c1","name":"grep","input":{}}]`),
			Metadata: map[string]interface{}{"llm_provider": "openai_codex", "llm_duration_ms": 2500, "llm_usage": usage}},
		{ID: "result", Role: "tool", Timestamp: now.Add(time.Second), ToolResults: json.RawMessage(`[{"tool_call_id":"c1","content":"x","duration_ms":340}]`)},
	}}
	for _, row := range []*Session{cli, native} {
		if err := store.SaveSession(row); err != nil {
			t.Fatal(err)
		}
	}

	runs, tools, err := store.ListLatencySamples("anthropic", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	run := runs[0]
	if run.Model != "opus" || run.DurationMS != 60000 || run.APIDurationMS != 40000 || run.Turns != 4 ||
		run.TTFTMS == nil || *run.TTFTMS != 900 || run.InputTokens != 1000 || run.OutputTokens != 50 ||
		!run.StartedAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("run = %+v", run)
	}
	byName := map[string]ToolLatencySample{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	if len(tools) != 2 || byName["Bash"].DurationMS != 1200 || !byName["Bash"].At.Equal(now.Add(-30*time.Second)) ||
		!byName["Read"].IsError || !byName["Read"].At.Equal(now) {
		t.Fatalf("cli tools = %+v", tools)
	}

	runs, tools, err = store.ListLatencySamples("openai_codex", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].DurationMS != 2500 || runs[0].Turns != 0 || runs[0].TTFTMS != nil {
		t.Fatalf("native runs = %+v", runs)
	}
	if len(tools) != 1 || tools[0].Name != "grep" || tools[0].DurationMS != 340 || !tools[0].At.Equal(now.Add(time.Second)) {
		t.Fatalf("native tools = %+v", tools)
	}
}
