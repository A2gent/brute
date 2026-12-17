package lmstudio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/llm"
)

func TestSupportsReasoningEffort(t *testing.T) {
	cases := []struct {
		baseURL string
		model   string
		want    bool
	}{
		{"https://api.x.ai/v1", "grok-4.7", true},
		{"https://api.x.ai/v1", "grok-4.5-fast", true},
		{"https://api.x.ai/v1", "grok-4.20-multi-agent", true},
		{"https://api.x.ai/v1", "grok-3-mini", true},
		{"https://api.x.ai/v1", "grok-4", false},
		{"https://api.x.ai/v1", "grok-4.50", false},
		{"https://generativelanguage.googleapis.com/v1beta/openai", "gemini-3-pro", true},
		{"https://generativelanguage.googleapis.com/v1beta/openai", "models/gemini-2.5-flash", true},
		{"https://generativelanguage.googleapis.com/v1beta/openai", "gemini-2.0-flash", false},
		{"https://openrouter.ai/api/v1", "x-ai/grok-4.7", true},
		{"https://openrouter.ai/api/v1", "deepseek/deepseek-v4.1-flash-1017", true},
		{"https://api.deepseek.com", "deepseek-flash", true},
		{"http://localhost:1234/v1", "grok-4.7", false},
	}
	for _, tc := range cases {
		if got := SupportsReasoningEffort(tc.baseURL, tc.model); got != tc.want {
			t.Errorf("SupportsReasoningEffort(%q, %q) = %v, want %v", tc.baseURL, tc.model, got, tc.want)
		}
	}
}

func TestRequestReasoningEffortGatesByUpstream(t *testing.T) {
	if got := NewClient("", "grok-4.7", "https://api.x.ai/v1").requestReasoningEffort("grok-4.7", " High "); got != "high" {
		t.Fatalf("xai effort = %q, want high", got)
	}
	if got := NewClient("", "deepseek/deepseek-v4.1-flash-1017", "https://openrouter.ai/api/v1").requestReasoningEffort("deepseek/deepseek-v4.1-flash-1017", " High "); got != "high" {
		t.Fatalf("openrouter effort = %q, want high", got)
	}
	if got := NewClient("", "qwen", "http://localhost:1234/v1").requestReasoningEffort("qwen", "high"); got != "" {
		t.Fatalf("lm studio effort = %q, want empty", got)
	}
	proxy := NewClient("", "grok-4", "http://127.0.0.1:5445/providers/grok")
	proxy.ErrorLabel = "grok (via parent proxy)"
	if got := proxy.requestReasoningEffort("grok-4", "low"); got != "low" {
		t.Fatalf("parent proxy effort = %q, want low", got)
	}
}

func TestChatOmitsReasoningEffortForUnsupportedUpstream(t *testing.T) {
	for _, tc := range []struct {
		name       string
		errorLabel string
		want       any
	}{
		{name: "local", want: nil},
		{name: "parent proxy", errorLabel: "grok (via parent proxy)", want: "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&body)
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`))
			}))
			defer server.Close()
			client := NewClient("", "m", server.URL)
			client.ErrorLabel = tc.errorLabel
			if _, err := client.Chat(context.Background(), &llm.ChatRequest{
				Messages:        []llm.Message{{Role: "user", Content: "hi"}},
				ReasoningEffort: "medium",
			}); err != nil {
				t.Fatal(err)
			}
			if got := body["reasoning_effort"]; got != tc.want {
				t.Fatalf("reasoning_effort = %#v, want %#v", got, tc.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestChatSendsReasoningEffortForOpenRouter(t *testing.T) {
	var body map[string]any
	client := NewClient("sk-or", "deepseek/deepseek-v4.1-flash-1017", "https://openrouter.ai/api/v1")
	client.httpClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)),
				Request:    r,
			}, nil
		}),
	}
	if _, err := client.Chat(context.Background(), &llm.ChatRequest{
		Messages:        []llm.Message{{Role: "user", Content: "hi"}},
		ReasoningEffort: "high",
	}); err != nil {
		t.Fatal(err)
	}
	if got := body["reasoning_effort"]; got != "high" {
		t.Fatalf("reasoning_effort = %#v, want high", got)
	}
}
