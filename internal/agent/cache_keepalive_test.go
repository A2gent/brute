package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/promptcache"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

type keepaliveLLM struct {
	mu       sync.Mutex
	requests []llm.ChatRequest
	real     int
	pingErr  error
}

func (c *keepaliveLLM) Chat(_ context.Context, request *llm.ChatRequest) (*llm.ChatResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, *request)
	if request.MaxTokens == cacheKeepalivePingMaxTokens {
		if c.pingErr != nil {
			return nil, c.pingErr
		}
		return &llm.ChatResponse{Usage: llm.TokenUsage{InputTokens: 1000, CachedInputTokens: 900, OutputTokens: 16}}, nil
	}
	c.real++
	if c.real == 1 {
		return &llm.ChatResponse{
			ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "slow", Input: `{}`}},
			Usage:     llm.TokenUsage{InputTokens: 1000, OutputTokens: 20, CachedInputTokens: 800},
		}, nil
	}
	return &llm.ChatResponse{Content: "done", Usage: llm.TokenUsage{InputTokens: 1100, OutputTokens: 5}}, nil
}

func (c *keepaliveLLM) snapshot() (pings []llm.ChatRequest, real []llm.ChatRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, request := range c.requests {
		if request.MaxTokens == cacheKeepalivePingMaxTokens {
			pings = append(pings, request)
		} else {
			real = append(real, request)
		}
	}
	return pings, real
}

type slowTool struct {
	duration time.Duration
	clamped  chan bool
}

func (t *slowTool) Name() string                   { return "slow" }
func (t *slowTool) Description() string            { return "sleeps" }
func (t *slowTool) Schema() map[string]interface{} { return map[string]interface{}{"type": "object"} }
func (t *slowTool) Execute(ctx context.Context, _ json.RawMessage) (*tools.Result, error) {
	_, clamped := promptcache.ClampWait(ctx, time.Hour)
	t.clamped <- clamped
	time.Sleep(t.duration)
	return &tools.Result{Success: true, Output: "slept"}, nil
}

func runKeepaliveAgent(t *testing.T, cfg Config, client *keepaliveLLM) (*session.Session, llm.TokenUsage, bool) {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	sm := session.NewManager(store)
	sess, err := sm.Create("build")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sess.AddUserMessage("wait for the build")
	manager := tools.NewManager(t.TempDir())
	tool := &slowTool{duration: 400 * time.Millisecond, clamped: make(chan bool, 1)}
	manager.Register(tool)
	cfg.MaxSteps = 5
	cfg.PromptCachePolicy = func(provider, model string, observedTTL time.Duration) (promptcache.Policy, bool) {
		policy, ok := promptcache.PolicyFor(provider, model, "in_memory", observedTTL)
		if !ok || !policy.KeepWarm() {
			return policy, ok
		}
		return promptcache.Policy{TTL: 100 * time.Millisecond}, true
	}
	_, usage, err := New(cfg, client, manager, sm).Run(context.Background(), sess, "wait for the build")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return sess, usage, <-tool.clamped
}

func TestCacheKeepalivePingsReplayLastRequestDuringSlowTool(t *testing.T) {
	client := &keepaliveLLM{}
	sess, usage, clamped := runKeepaliveAgent(t, Config{Provider: "openai", Model: "gpt-5.4"}, client)

	pings, real := client.snapshot()
	if len(real) != 2 {
		t.Fatalf("real requests = %d, want 2", len(real))
	}
	if len(pings) == 0 || len(pings) > promptcache.MaxRefreshes {
		t.Fatalf("pings = %d, want 1..%d during the slow tool", len(pings), promptcache.MaxRefreshes)
	}
	for _, ping := range pings {
		if !reflect.DeepEqual(ping.Messages, real[0].Messages) || ping.SystemPrompt != real[0].SystemPrompt ||
			!reflect.DeepEqual(ping.Tools, real[0].Tools) || ping.SessionID != real[0].SessionID || ping.PromptCacheKey != real[0].PromptCacheKey {
			t.Fatalf("ping must replay the last request prefix:\nping=%+v\nreal=%+v", ping, real[0])
		}
		if ping.ReasoningEffort != real[0].ReasoningEffort || ping.Store {
			t.Fatalf("ping effort=%q store=%v, want unchanged effort and no store", ping.ReasoningEffort, ping.Store)
		}
	}
	if clamped {
		t.Fatal("blocking tools must not be clamped while pings keep the cache warm")
	}
	wantInput := 1000 + 1100 + 1000*len(pings)
	if usage.InputTokens != wantInput || usage.CachedInputTokens != 800+900*len(pings) {
		t.Fatalf("usage = %+v, want ping spend included (input %d)", usage, wantInput)
	}
	if billed := metadataFloat(sess.Metadata, metadataBilledInputTokens); int(billed) != wantInput {
		t.Fatalf("billed input = %v, want %d", billed, wantInput)
	}
	if current := metadataFloat(sess.Metadata, metadataCurrentContextTokens); current != 1100 {
		t.Fatalf("current context = %v, want 1100 from the last real request, not a ping", current)
	}
	for _, message := range sess.Messages {
		if message.Role == "assistant" && message.Content == "" && len(message.ToolCalls) == 0 {
			t.Fatalf("ping leaked into the transcript: %+v", message)
		}
	}
	if len(sess.Messages) != 4 {
		t.Fatalf("transcript has %d messages, want user, tool call, tool result, answer", len(sess.Messages))
	}

	time.Sleep(300 * time.Millisecond)
	if later, _ := client.snapshot(); len(later) != len(pings) {
		t.Fatalf("pings kept running after tools finished: %d -> %d", len(pings), len(later))
	}
}

func TestCacheKeepaliveSkipsPings(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cfg         Config
		pingErr     error
		wantPings   int
		wantClamped bool
	}{
		{name: "unknown provider", cfg: Config{Provider: "lmstudio", Model: "qwen"}},
		{name: "stateful responses fall back to clamped waits", cfg: Config{Provider: "openai", Model: "gpt-5.4", UsePreviousResponse: true}, wantClamped: true},
		{name: "claude cli hour-long cache needs no keepalive", cfg: Config{Provider: "anthropic", Model: "claude-sonnet-4-5"}},
		{name: "codex falls back to clamped waits", cfg: Config{Provider: "openai_codex", Model: "gpt-5.5"}, wantClamped: true},
		{name: "older openai model falls back to clamped waits", cfg: Config{Provider: "openai", Model: "gpt-4.1", UsePreviousResponse: false}, wantClamped: true},
		{name: "ping error stops the batch", cfg: Config{Provider: "openai", Model: "gpt-5.4"}, pingErr: context.DeadlineExceeded, wantPings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &keepaliveLLM{pingErr: tc.pingErr}
			sess, _, clamped := runKeepaliveAgent(t, tc.cfg, client)
			promptcache.ResetSession(sess.ID)
			pings, real := client.snapshot()
			if len(pings) != tc.wantPings || len(real) != 2 {
				t.Fatalf("pings = %d real = %d, want %d and 2", len(pings), len(real), tc.wantPings)
			}
			if clamped != tc.wantClamped {
				t.Fatalf("clamped = %v, want %v", clamped, tc.wantClamped)
			}
		})
	}
}
