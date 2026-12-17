package antigravitycli

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestBuildArgsUsesHeadlessStreamJSON(t *testing.T) {
	t.Setenv("AAGENT_ANTIGRAVITY_CLI_SKIP_PERMISSIONS", "")
	client := NewClientWithOptions("gemini-3.8-flash-low", Options{WorkDir: t.TempDir()})
	got := strings.Join(client.buildArgs("gemini-3.8-flash-low", "hi"), " ")
	want := "--print hi --output-format stream-json --model gemini-3.8-flash-low --dangerously-skip-permissions"
	if got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}

	t.Setenv("AAGENT_ANTIGRAVITY_CLI_SKIP_PERMISSIONS", "false")
	client = NewClientWithOptions("", Options{WorkDir: t.TempDir()})
	if strings.Contains(strings.Join(client.buildArgs(client.model, "hi"), " "), "--dangerously-skip-permissions") {
		t.Fatal("skip-permissions must be disabled by env")
	}
}

func TestNormalizeModelMapsGeminiAPIIDs(t *testing.T) {
	cases := map[string]string{
		"":                       DefaultModel,
		"gemini-4-hydrogen":      "gemini-4-hydrogen-medium",
		"gemini-4-neon-high":     "gemini-4-neon-high",
		"google/gemini-4-neon":   "gemini-4-neon-medium",
		"claude-sonnet-5-5-high": "claude-sonnet-5-5-high",
	}
	for in, want := range cases {
		if got := NormalizeModel(in); got != want {
			t.Errorf("NormalizeModel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseModelList(t *testing.T) {
	got := parseModelList("Fetching available models...\ngemini-4-neon-high\tGemini 4 Neon (High)\ngemini-3.8-flash-low\tGemini 3.8 Flash (Low)\n")
	if strings.Join(got, ",") != "gemini-4-neon-high,gemini-3.8-flash-low" {
		t.Fatalf("unexpected models: %v", got)
	}
}

const fakeStream = `{"event":"init","conversation_id":"c1","init":{"model":"gemini-3.8-flash-low","cwd":"/tmp"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"ls"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"ls"},"output":"a.txt"}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"PO"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"NG"}}
{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"PONG\n","usage":{"input_tokens":10,"output_tokens":2,"thinking_tokens":1,"cache_read_tokens":5}}}`

func writeFakeAgy(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AAGENT_ANTIGRAVITY_CLI_PATH", path)
}

func TestChatStreamParsesFakeAgyOutput(t *testing.T) {
	streamFile := filepath.Join(t.TempDir(), "stream.jsonl")
	if err := os.WriteFile(streamFile, []byte(fakeStream+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	writeFakeAgy(t, `printf '%s\n' "$@" > `+argsFile+`
cat `+streamFile+"\n")

	client := NewClientWithOptions("gemini-4-hydrogen", Options{WorkDir: t.TempDir()})
	var events []llm.StreamEvent
	resp, err := client.ChatStream(context.Background(), &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "ping"}}}, func(e llm.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.Content != "PONG" || resp.ResponseID != "c1" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp.Usage.InputTokens != 15 || resp.Usage.CachedInputTokens != 5 || resp.Usage.OutputTokens != 2 || resp.Usage.ReasoningTokens != 1 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, string(e.Type))
	}
	if got := strings.Join(kinds, ","); got != "tool_started,tool_output,tool_completed,content_delta,content_delta,usage" {
		t.Fatalf("unexpected events: %s", got)
	}
	if events[0].ToolInputDelta != `{"CommandLine":"ls"}` {
		t.Fatalf("tool_started input = %q, want %q", events[0].ToolInputDelta, `{"CommandLine":"ls"}`)
	}
	args, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(args), "--model\ngemini-4-hydrogen-medium\n") {
		t.Fatalf("model not normalized in args:\n%s", args)
	}
}

func TestChatReportsAuthError(t *testing.T) {
	writeFakeAgy(t, `echo 'Error: authentication timed out.'
echo '{"event":"result","result":{"status":"ERROR","error":"authentication failed or timed out"}}'
exit 1
`)
	client := NewClientWithOptions("", Options{WorkDir: t.TempDir()})
	_, err := client.Chat(context.Background(), &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err == nil || !strings.Contains(err.Error(), "authentication failed") || !strings.Contains(err.Error(), "Google Sign-In") {
		t.Fatalf("expected auth error with hint, got %v", err)
	}
}

func TestChatPassesImageAttachmentsAsFiles(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	copyDir := t.TempDir()
	writeFakeAgy(t, `printf '%s\n' "$@" > `+argsFile+`
for path in $(grep -o 'saved at [^ ]*' `+argsFile+` | cut -d' ' -f3); do cp "$path" `+copyDir+`/; done
echo '{"event":"result","result":{"status":"SUCCESS","response":"seen"}}'
`)
	client := NewClientWithOptions("", Options{WorkDir: t.TempDir()})
	request := &llm.ChatRequest{Messages: []llm.Message{
		{Role: "user", Content: "first", Images: []llm.Image{{Name: "../old.png", MediaType: "image/png", DataBase64: base64.StdEncoding.EncodeToString([]byte("old"))}}},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Images: []llm.Image{
			{URL: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("new"))},
			{URL: "https://example.com/remote.png"},
			{Name: "broken", MediaType: "image/png", DataBase64: "%%%"},
		}},
	}}
	if _, err := client.Chat(context.Background(), request); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	for name, want := range map[string]string{"image-1.png": "old", "image-2.jpg": "new"} {
		got, err := os.ReadFile(filepath.Join(copyDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: got %q, err %v", name, got, err)
		}
	}
	args, _ := os.ReadFile(argsFile)
	for _, want := range []string{"https://example.com/remote.png", "[Image attachment unavailable: broken]"} {
		if !strings.Contains(string(args), want) {
			t.Fatalf("prompt lost %q:\n%s", want, args)
		}
	}
	_, path, _ := strings.Cut(string(args), "saved at ")
	path, _, _ = strings.Cut(path, " ")
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("image directory was not removed: %q, err %v", path, err)
	}
	if len(request.Messages[0].Images) != 1 || request.Messages[0].Content != "first" {
		t.Fatalf("caller request was modified: %+v", request.Messages[0])
	}
}

func TestStreamUnwrapsA2gentMCPToolCalls(t *testing.T) {
	var events []llm.StreamEvent
	state := newStreamState(func(e llm.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	lines := []string{
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"a2gent","ToolName":"question","Arguments":{"header":"Upgrade","question":"Proceed?","options":[{"label":"Yes"}]}}}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"a2gent","ToolName":"question","Arguments":{"header":"Upgrade","question":"Proceed?","options":[{"label":"Yes"}]}},"output":"Question delivered to the user."}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"other","ToolName":"question","Arguments":{"k":"v"}},"output":"ok"}}}`,
	}
	for _, line := range lines {
		if err := state.handleLine([]byte(line)); err != nil {
			t.Fatalf("handleLine: %v", err)
		}
	}
	if len(events) != 6 {
		t.Fatalf("event count = %d, want 6", len(events))
	}
	for i := 0; i < 3; i++ {
		if events[i].ToolCallName != "question" {
			t.Fatalf("event[%d] ToolCallName = %q, want question", i, events[i].ToolCallName)
		}
	}
	if got := events[2].ToolInputDelta; got != `{"header":"Upgrade","question":"Proceed?","options":[{"label":"Yes"}]}` {
		t.Fatalf("unwrapped input = %q", got)
	}
	if events[3].ToolCallName != "call_mcp_tool" || events[5].ToolCallName != "call_mcp_tool" {
		t.Fatalf("non-a2gent MCP tool should not be unwrapped: %+v / %+v", events[3], events[5])
	}
}

func TestStreamEmitsToolUpdatedWhenActiveInputArrivesLater(t *testing.T) {
	var events []llm.StreamEvent
	state := newStreamState(func(e llm.StreamEvent) error {
		events = append(events, e)
		return nil
	})
	lines := []string{
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command"}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"python3 deploy.py"}}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"python3 deploy.py"}}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","output":"ok"}}}`,
	}
	for _, line := range lines {
		if err := state.handleLine([]byte(line)); err != nil {
			t.Fatalf("handleLine: %v", err)
		}
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, string(e.Type))
	}
	if got := strings.Join(kinds, ","); got != "tool_started,tool_updated,tool_output,tool_completed" {
		t.Fatalf("events = %s, want tool_started,tool_updated,tool_output,tool_completed", got)
	}
	if events[0].ToolInputDelta != "" {
		t.Fatalf("tool_started input = %q, want empty", events[0].ToolInputDelta)
	}
	if events[1].ToolInputDelta != `{"CommandLine":"python3 deploy.py"}` {
		t.Fatalf("tool_updated input = %q", events[1].ToolInputDelta)
	}
	if events[3].ToolInputDelta != `{"CommandLine":"python3 deploy.py"}` {
		t.Fatalf("tool_completed input = %q, want preserved active input", events[3].ToolInputDelta)
	}
}
