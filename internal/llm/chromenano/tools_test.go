package chromenano

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

var testTools = []llm.ToolDefinition{
	{Name: "bash", Description: "Run a shell command. Long text.", InputSchema: map[string]any{
		"properties": map[string]any{"command": map[string]any{"type": "string"}, "timeout": map[string]any{"type": "integer"}},
		"required":   []any{"command"},
	}},
	{Name: "read", Description: "Read a file", InputSchema: map[string]any{
		"properties": map[string]any{"path": map[string]any{"type": "string"}},
	}},
}

func TestParseToolReply(t *testing.T) {
	tests := []struct {
		name    string
		reply   string
		content string
		calls   []llm.ToolCall
	}{
		{
			name:  "valid call with typed arg",
			reply: `<tool_call name="bash"><arg name="command">ls -la</arg><arg name="timeout">30</arg></tool_call>`,
			calls: []llm.ToolCall{{ID: "nano_call_1", Name: "bash", Input: `{"command":"ls -la","timeout":30}`}},
		},
		{
			name:    "final answer",
			reply:   "<final>All done.</final>",
			content: "All done.",
		},
		{
			name:    "plain text passes through",
			reply:   "  just text ",
			content: "just text",
		},
		{
			name:    "malformed unclosed call",
			reply:   `<tool_call name="bash"><arg name="command">ls`,
			content: `<tool_call name="bash"><arg name="command">ls`,
		},
		{
			name:    "unknown tool ignored",
			reply:   `<tool_call name="nope"><arg name="x">1</arg></tool_call>`,
			content: `<tool_call name="nope"><arg name="x">1</arg></tool_call>`,
		},
		{
			name:  "multiple calls",
			reply: `<tool_call name="read"><arg name="path">a.go</arg></tool_call>` + "\n" + `<tool_call name="read"><arg name="path">b.go</arg></tool_call>`,
			calls: []llm.ToolCall{
				{ID: "nano_call_1", Name: "read", Input: `{"path":"a.go"}`},
				{ID: "nano_call_2", Name: "read", Input: `{"path":"b.go"}`},
			},
		},
		{
			name:  "fenced json call with arg key",
			reply: "```tool_call\n{\n  \"name\": \"bash\",\n  \"arg\": {\n    \"command\": \"ls\",\n    \"timeout\": \"5\"\n  }\n}\n```",
			calls: []llm.ToolCall{{ID: "nano_call_1", Name: "bash", Input: `{"command":"ls","timeout":5}`}},
		},
		{
			name:    "fenced json call with text and arguments key",
			reply:   "Looking.\n```json\n{\"name\":\"read\",\"arguments\":{\"path\":\"a.go\"}}\n```",
			content: "Looking.",
			calls:   []llm.ToolCall{{ID: "nano_call_1", Name: "read", Input: `{"path":"a.go"}`}},
		},
		{
			name:  "bare json array of calls",
			reply: `[{"name":"read","args":{"path":"a.go"}},{"name":"read","args":{"path":"b.go"}}]`,
			calls: []llm.ToolCall{
				{ID: "nano_call_1", Name: "read", Input: `{"path":"a.go"}`},
				{ID: "nano_call_2", Name: "read", Input: `{"path":"b.go"}`},
			},
		},
		{
			name:    "fenced code that is not a call stays text",
			reply:   "Example:\n```json\n{\"name\":\"x\"}\n```",
			content: "Example:\n```json\n{\"name\":\"x\"}\n```",
		},
		{
			name:    "text with call",
			reply:   `Checking. <tool_call name="read"><arg name="path">a.go</arg></tool_call>`,
			content: "Checking.",
			calls:   []llm.ToolCall{{ID: "nano_call_1", Name: "read", Input: `{"path":"a.go"}`}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content, calls := ParseToolReply(tt.reply, testTools)
			if content != tt.content || !reflect.DeepEqual(calls, tt.calls) {
				t.Fatalf("content=%q calls=%+v", content, calls)
			}
		})
	}
}

func TestToolInstructionsAreCompact(t *testing.T) {
	got := toolInstructions(testTools)
	for _, want := range []string{"- bash(command:string, timeout?:integer): Run a shell command.", "- read(path?:string): Read a file", "plain text"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "<final>") {
		t.Fatalf("placeholder tag is copied verbatim by Nano: %q", got)
	}
}

func TestChatWithToolsReturnsToolCalls(t *testing.T) {
	transport := &fakeTransport{result: `{"text":"<tool_call name=\"read\"><arg name=\"path\">x</arg></tool_call>"}`}
	resp, err := NewClient(transport, "").Chat(context.Background(), &llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "read x"}},
		Tools:    testTools,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != "tool_use" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read" {
		t.Fatalf("unexpected response %+v", resp)
	}
}

func TestToolPromptTrimsHistoryToBudget(t *testing.T) {
	big := strings.Repeat("word ", 1500)
	messages := []llm.Message{
		{Role: "user", Content: "first " + big},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "1", Name: "read", Input: `{"path":"a"}`}}},
		{Role: "tool", ToolResults: []llm.ToolResult{{Name: "read", Content: big}}},
		{Role: "assistant", Content: big},
		{Role: "user", Content: "latest question"},
	}
	got := buildToolPromptMessages(&llm.ChatRequest{SystemPrompt: "base", Messages: messages, Tools: testTools})
	total := 0
	for _, m := range got {
		total += approxTokens(m.Content)
	}
	if total > ContextWindow-outputReserveTokens {
		t.Fatalf("over budget: %d", total)
	}
	if got[0].Role != "system" || got[len(got)-1].Role != "user" || !strings.Contains(got[len(got)-1].Content, "latest question") {
		t.Fatalf("unexpected shape %+v", got)
	}
}

func TestToolHistoryRendersCallsAndResults(t *testing.T) {
	got := buildToolPromptMessages(&llm.ChatRequest{
		Tools: testTools,
		Messages: []llm.Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{Name: "read", Input: `{"path":"a"}`}}},
			{Role: "tool", ToolResults: []llm.ToolResult{{Name: "read", Content: "data"}}},
		},
	})
	if got[2].Content != `<tool_call name="read"><arg name="path">a</arg></tool_call>` || got[3].Content != "Tool result (read):\ndata" {
		t.Fatalf("unexpected history %+v", got)
	}
}
