package chromenano

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

type fakeTransport struct {
	action string
	params map[string]any
	events []string
	result string
	err    error
}

func (f *fakeTransport) Call(_ context.Context, action string, params map[string]any, onEvent func(json.RawMessage)) (json.RawMessage, error) {
	f.action = action
	f.params = params
	if onEvent != nil {
		for _, event := range f.events {
			onEvent(json.RawMessage(event))
		}
	}
	return json.RawMessage(f.result), f.err
}

func TestClientChatSendsPromptAndParsesResult(t *testing.T) {
	transport := &fakeTransport{result: `{"text":"Fix login bug","input_usage":42}`}
	client := NewClient(transport, "")
	resp, err := client.Chat(context.Background(), &llm.ChatRequest{
		SystemPrompt: "Write a session title.",
		Messages:     []llm.Message{{Role: "user", Content: "The login form crashes"}},
		Temperature:  0.2,
		JSONSchema:   map[string]any{"type": "object"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "Fix login bug" || resp.Model != DefaultModel || resp.Usage.InputTokens != 42 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if transport.action != ActionPrompt || transport.params["stream"] != false || transport.params["temperature"] != 0.2 {
		t.Fatalf("unexpected params: %s %#v", transport.action, transport.params)
	}
	if _, ok := transport.params["response_constraint"]; !ok {
		t.Fatalf("expected JSON schema to be forwarded as response_constraint")
	}
	messages := transport.params["messages"].([]PromptMessage)
	if len(messages) != 2 || messages[0].Role != "system" || messages[1].Role != "user" {
		t.Fatalf("unexpected messages: %+v", messages)
	}
}

func TestClientChatStreamForwardsDeltas(t *testing.T) {
	transport := &fakeTransport{
		events: []string{`{"type":"delta","text":"Hel"}`, `{"type":"other"}`, `{"type":"delta","text":"lo"}`},
		result: `{"text":"Hello"}`,
	}
	var streamed string
	resp, err := NewClient(transport, "gemini-nano").ChatStream(context.Background(), &llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
	}, func(event llm.StreamEvent) error {
		streamed += event.ContentDelta
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if streamed != "Hello" || resp.Content != "Hello" || transport.params["stream"] != true {
		t.Fatalf("streamed=%q resp=%+v params=%#v", streamed, resp, transport.params)
	}
}

func TestClientChatStreamEmitsToolEventsInsteadOfXML(t *testing.T) {
	transport := &fakeTransport{
		events: []string{
			`{"type":"delta","text":"Reading. <tool_"}`,
			`{"type":"delta","text":"call name=\"read\"><arg name=\"path\">a.go</arg>"}`,
			`{"type":"delta","text":"</tool_call><tool_call name=\"unknown\"></tool_call>"}`,
			`{"type":"delta","text":"<tool_call name=\"read\"><arg name=\"limit\">5</arg></tool_call>"}`,
		},
		result: `{"text":"Reading. <tool_call name=\"read\"><arg name=\"path\">a.go</arg></tool_call><tool_call name=\"unknown\"></tool_call><tool_call name=\"read\"><arg name=\"limit\">5</arg></tool_call>"}`,
	}
	tools := []llm.ToolDefinition{{Name: "read", InputSchema: map[string]any{
		"properties": map[string]any{"path": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"}},
	}}}
	var streamed string
	var events []llm.StreamEvent
	resp, err := NewClient(transport, "").ChatStream(context.Background(), &llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "read a.go"}},
		Tools:    tools,
	}, func(event llm.StreamEvent) error {
		if event.Type == llm.StreamEventContentDelta {
			streamed += event.ContentDelta
		} else {
			events = append(events, event)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if streamed != "Reading. " {
		t.Fatalf("unexpected content deltas: %q", streamed)
	}
	wantContent, wantCalls := ParseToolReply(`Reading. <tool_call name="read"><arg name="path">a.go</arg></tool_call><tool_call name="unknown"></tool_call><tool_call name="read"><arg name="limit">5</arg></tool_call>`, tools)
	if resp.Content != wantContent || resp.StopReason != "tool_use" || len(resp.ToolCalls) != 2 || len(wantCalls) != 2 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(events) != 4 {
		t.Fatalf("expected 4 tool events, got %+v", events)
	}
	for i, call := range resp.ToolCalls {
		if call != wantCalls[i] {
			t.Fatalf("tool call %d changed: %+v", i, call)
		}
		started, completed := events[2*i], events[2*i+1]
		if started.Type != llm.StreamEventToolStarted || started.ToolCallIndex != i || started.ToolCallID != call.ID || started.ToolCallName != call.Name {
			t.Fatalf("unexpected started event: %+v", started)
		}
		if completed.Type != llm.StreamEventToolInputCompleted || completed.ToolCallID != call.ID || completed.ToolCallName != call.Name || completed.ToolInputDelta != call.Input {
			t.Fatalf("unexpected completed event: %+v", completed)
		}
	}
	if resp.ToolCalls[0].ID != "nano_call_1" || resp.ToolCalls[1].ID != "nano_call_3" || resp.ToolCalls[1].Input != `{"limit":5}` {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
}

func TestClientChatStreamEmitsToolEventsForPythonCall(t *testing.T) {
	reply := "```tool_code\nfind_files(max_depth=2, filepath='/tmp/x')\n```"
	transport := &fakeTransport{
		events: []string{
			`{"type":"delta","text":"` + "```tool_code" + `\nfind_files(max_depth=2, "}`,
			`{"type":"delta","text":"filepath='/tmp/x')\n` + "```" + `"}`,
		},
		result: `{"text":"` + strings.ReplaceAll(reply, "\n", `\n`) + `"}`,
	}
	var events []llm.StreamEvent
	resp, err := NewClient(transport, "").ChatStream(context.Background(), &llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "list"}},
		Tools:    testTools,
	}, func(event llm.StreamEvent) error {
		if event.Type != llm.StreamEventContentDelta {
			events = append(events, event)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "" || resp.StopReason != "tool_use" || len(resp.ToolCalls) != 1 || len(events) != 2 {
		t.Fatalf("unexpected response %+v events %+v", resp, events)
	}
	call := resp.ToolCalls[0]
	if events[0].Type != llm.StreamEventToolStarted || events[0].ToolCallID != call.ID || events[0].ToolCallName != "find_files" {
		t.Fatalf("unexpected started event: %+v", events[0])
	}
	if events[1].Type != llm.StreamEventToolInputCompleted || events[1].ToolInputDelta != `{"filepath":"/tmp/x","max_depth":2}` || events[1].ToolInputDelta != call.Input {
		t.Fatalf("unexpected completed event: %+v", events[1])
	}
}

func TestClientRejectsBadTranscripts(t *testing.T) {
	client := NewClient(&fakeTransport{result: `{}`}, "")
	if _, err := client.Chat(context.Background(), &llm.ChatRequest{Messages: []llm.Message{{Role: "assistant", Content: "x"}}}); err == nil {
		t.Fatal("expected error for transcript without trailing user message")
	}
}

func TestClientWrapsTransportErrors(t *testing.T) {
	client := NewClient(&fakeTransport{err: errors.New("QuotaExceededError")}, "")
	_, err := client.Chat(context.Background(), &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err == nil || err.Error() != "chrome built-in AI: QuotaExceededError" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBuildPromptMessagesMergesSystemAndConsecutiveRoles(t *testing.T) {
	got := BuildPromptMessages(&llm.ChatRequest{
		SystemPrompt: "base",
		Messages: []llm.Message{
			{Role: "system", Content: "extra"},
			{Role: "user", Content: "a"},
			{Role: "assistant", Content: ""},
			{Role: "user", Content: "b"},
			{Role: "assistant", Content: "c"},
			{Role: "tool", ToolResults: []llm.ToolResult{{Content: "result"}}},
		},
	})
	want := []PromptMessage{
		{Role: "system", Content: "base\n\nextra"},
		{Role: "user", Content: "a\n\nb"},
		{Role: "assistant", Content: "c"},
		{Role: "user", Content: "result"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("message %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}
