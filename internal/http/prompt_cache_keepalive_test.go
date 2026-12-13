package http

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/promptcache"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
)

func TestWaitForAgentClampsWaitToCacheSafeSlice(t *testing.T) {
	s := newMCPBridgeTestServer(t)
	parentCtx, _ := delegationJobTestContext(t, s)
	release := make(chan struct{})
	result, err := s.startDelegationJob(parentCtx, "reviewer", func(ctx context.Context) (*tools.Result, error) {
		tools.ReportProgress(ctx, tools.ProgressEvent{Metadata: map[string]interface{}{"child_session_id": "child-1"}})
		<-release
		return &tools.Result{Success: true, Output: `{"response":"done"}`}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID, _ := decodeJobOutput(t, result)["job_id"].(string)
	args := json.RawMessage(`{"job_id":"` + jobID + `","max_wait_seconds":60}`)

	policy := promptcache.Policy{TTL: 250 * time.Millisecond}
	tracker := promptcache.NewTracker()
	sessionID, _ := parentCtx.Value("session_id").(string)
	ctx := promptcache.WithWait(parentCtx, promptcache.Wait{SessionID: sessionID, Policy: policy, Tracker: tracker})

	wait := &waitForAgentTool{server: s}
	start := time.Now()
	pending, _ := wait.Execute(ctx, args)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("clamped wait took %v, want about one %s slice", elapsed, policy.Slice())
	}
	if decodeJobOutput(t, pending)["status"] != "running" {
		t.Fatalf("expected running status, got %+v", pending)
	}

	close(release)
	final, _ := wait.Execute(ctx, args)
	if final == nil || !final.Success || final.Output != `{"response":"done"}` {
		t.Fatalf("unexpected final result: %+v", final)
	}
	for range promptcache.MaxRefreshes - 1 {
		tracker.Clamp(sessionID, policy, time.Minute, time.Now())
	}
	if _, clamped := tracker.Clamp(sessionID, policy, time.Minute, time.Now()); !clamped {
		t.Fatal("a finished job must reset the keepalive window")
	}
}

func TestSessionKeepalivePolicyResolvesServingProvider(t *testing.T) {
	s := &Server{config: config.DefaultConfig()}
	for _, tc := range []struct {
		name     string
		metadata map[string]interface{}
		want     time.Duration
		clamps   bool
	}{
		{name: "first turn of a claude cli session", metadata: map[string]interface{}{"provider": "anthropic:work", "model": "claude-sonnet-4-5"}, want: time.Hour},
		{name: "claude reported a five minute cache", metadata: map[string]interface{}{"provider": "anthropic:work", "last_llm_provider": "anthropic:work", "last_llm_cache_ttl_seconds": 300.0}, want: 5 * time.Minute, clamps: true},
		{name: "aggregate served by claude", metadata: map[string]interface{}{"provider": "fallback_chain:primary", "last_llm_provider": "anthropic", "last_llm_model": "claude-sonnet-4-5"}, want: time.Hour},
		{name: "codex session", metadata: map[string]interface{}{"provider": "openai_codex", "model": "gpt-5.5"}, want: 5 * time.Minute, clamps: true},
		{name: "router picked openai with extended retention", metadata: map[string]interface{}{"provider": "automatic_router", "routed_provider": "openai", "routed_model": "gpt-5.4"}, want: 30 * time.Minute},
		{name: "active fallback node without cache ignores stale claude", metadata: map[string]interface{}{"provider": "fallback_chain:primary", "fallback_active_provider": "lmstudio", "last_llm_provider": "anthropic"}},
		{name: "provider without cache knowledge", metadata: map[string]interface{}{"provider": "lmstudio", "model": "qwen"}},
		{name: "no provider yet", metadata: map[string]interface{}{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := session.New("build")
			for key, value := range tc.metadata {
				sess.Metadata[key] = value
			}
			policy, ok := s.sessionKeepalivePolicy(sess)
			if ok != (tc.want > 0) || policy.TTL != tc.want {
				t.Fatalf("policy = %+v known=%v, want ttl %s", policy, ok, tc.want)
			}
			_, clamps := promptcache.ClampWait(s.withPromptCacheWait(context.Background(), sess), 24*time.Hour)
			promptcache.ResetSession(sess.ID)
			if clamps != tc.clamps {
				t.Fatalf("tool context clamps = %v, want %v", clamps, tc.clamps)
			}
		})
	}
}
