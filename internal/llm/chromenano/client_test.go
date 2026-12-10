package chromenano

import (
	"context"
	"encoding/json"
	"errors"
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

func TestClientRejectsToolsAndBadTranscripts(t *testing.T) {
	client := NewClient(&fakeTransport{result: `{}`}, "")
	_, err := client.Chat(context.Background(), &llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
		Tools:    []llm.ToolDefinition{{Name: "bash"}},
	})
	if !errors.Is(err, ErrToolsUnsupported) {
		t.Fatalf("expected ErrToolsUnsupported, got %v", err)
	}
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
