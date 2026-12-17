package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/lmstudio"
)

func TestLLMProxyRelaysReasoningContentBothWays(t *testing.T) {
	producer := proxyTestStreamingClient{final: &llm.ChatResponse{Content: "answer", ReasoningItems: llm.ReasoningContentItems("new thought")}}
	var received *llm.ChatRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req proxyChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		received, _ = buildProxyLLMRequest(&req, "deepseek-flash")
		if req.Stream {
			(&Server{}).handleLLMProxyChatCompletionsStream(w, r, producer, received, "deepseek-flash")
			return
		}
		_ = json.NewEncoder(w).Encode(proxyChatResponseFromLLM(producer.final, config.ProviderDeepSeek, "deepseek-flash"))
	}))
	defer server.Close()

	child := lmstudio.NewClient("", "deepseek-flash", server.URL)
	child.RelayReasoning = true
	request := &llm.ChatRequest{Messages: []llm.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello", ReasoningItems: llm.ReasoningContentItems("old thought")},
	}}
	for name, invoke := range map[string]func() (*llm.ChatResponse, error){
		"chat":   func() (*llm.ChatResponse, error) { return child.Chat(context.Background(), request) },
		"stream": func() (*llm.ChatResponse, error) { return child.ChatStream(context.Background(), request, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := invoke()
			if err != nil {
				t.Fatal(err)
			}
			if got := llm.ReasoningContent(received.Messages[1].ReasoningItems); got != "old thought" {
				t.Fatalf("parent received reasoning %q", got)
			}
			if got := llm.ReasoningContent(resp.ReasoningItems); got != "new thought" {
				t.Fatalf("child received reasoning %q", got)
			}
		})
	}
}
