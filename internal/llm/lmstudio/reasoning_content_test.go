package lmstudio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func stubClient(baseURL, reply string, body *map[string]any) *Client {
	client := NewClient("key", "deepseek-flash", baseURL)
	client.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		*body = nil
		_ = json.NewDecoder(r.Body).Decode(body)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
	})}
	return client
}

func requestMessage(t *testing.T, body map[string]any, index int) map[string]any {
	t.Helper()
	messages, _ := body["messages"].([]any)
	if index >= len(messages) {
		t.Fatalf("messages = %#v", messages)
	}
	return messages[index].(map[string]any)
}

func TestDeepSeekReplaysReasoningContent(t *testing.T) {
	const jsonReply = `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"","reasoning_content":"need the date","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_date","arguments":"{}"}}]}}]}`
	const streamReply = `data: {"choices":[{"delta":{"role":"assistant","content":null,"reasoning_content":"need "}}]}

data: {"choices":[{"delta":{"reasoning_content":"the date"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_date","arguments":"{}"}}]}}]}

data: {"choices":[{"delta":{"content":""},"finish_reason":"tool_calls"}]}

data: [DONE]
`
	for _, tc := range []struct {
		name   string
		reply  string
		invoke func(*Client, *llm.ChatRequest) (*llm.ChatResponse, error)
	}{
		{"chat", jsonReply, func(c *Client, r *llm.ChatRequest) (*llm.ChatResponse, error) { return c.Chat(context.Background(), r) }},
		{"stream", streamReply, func(c *Client, r *llm.ChatRequest) (*llm.ChatResponse, error) {
			return c.ChatStream(context.Background(), r, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			client := stubClient("https://api.deepseek.com", tc.reply, &body)
			request := &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "date?"}}}
			resp, err := tc.invoke(client, request)
			if err != nil {
				t.Fatal(err)
			}
			if got := llm.ReasoningContent(resp.ReasoningItems); got != "need the date" {
				t.Fatalf("captured reasoning = %q", got)
			}

			request.Messages = append(request.Messages,
				llm.Message{Role: "assistant", ToolCalls: resp.ToolCalls, ReasoningItems: resp.ReasoningItems},
				llm.Message{Role: "tool", ToolResults: []llm.ToolResult{{ToolCallID: "c1", Content: "today"}}},
				llm.Message{Role: "assistant", Content: "written by another provider"},
			)
			if _, err := tc.invoke(client, request); err != nil {
				t.Fatal(err)
			}
			if got := requestMessage(t, body, 1)["reasoning_content"]; got != "need the date" {
				t.Fatalf("replayed reasoning = %#v", got)
			}
			if got := requestMessage(t, body, 3)["reasoning_content"]; got != "" {
				t.Fatalf("missing reasoning must be sent as an empty string, got %#v", got)
			}
			for _, index := range []int{0, 2} {
				if _, ok := requestMessage(t, body, index)["reasoning_content"]; ok {
					t.Fatalf("message %d must not carry reasoning_content", index)
				}
			}
		})
	}
}

func TestOtherProvidersDoNotReceiveReasoningContent(t *testing.T) {
	var body map[string]any
	client := stubClient("https://api.x.ai/v1", `{"choices":[{"finish_reason":"stop","message":{"content":"ok","reasoning_content":"hidden"}}]}`, &body)
	resp, err := client.Chat(context.Background(), &llm.ChatRequest{Messages: []llm.Message{
		{Role: "assistant", Content: "a", ReasoningItems: llm.ReasoningContentItems("from deepseek")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := requestMessage(t, body, 0)["reasoning_content"]; ok || len(resp.ReasoningItems) != 0 {
		t.Fatalf("reasoning leaked: body=%#v items=%s", body, resp.ReasoningItems)
	}
}
