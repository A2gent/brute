package http

import (
	"context"
	"encoding/json"
	"fmt"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/quota"
	"github.com/A2gent/brute/internal/session"
)

func TestPreflightRecordsUsageSwitches(t *testing.T) {
	resetsAt := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	server, _ := preflightTestServer(t, 100, resetsAt)
	sess := sessionForPreflight(t, server)

	server.preflightFallbackStart(context.Background(), config.ProviderFallback, sess)
	if ts := session.ProviderTransitions(sess); len(ts) != 0 {
		t.Fatalf("snapshot without a run lease got %+v", ts)
	}
	setSessionFallbackStartIndex(sess, config.ProviderFallback, 0)

	ctx, release, err := server.sessionManager.AcquireRun(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	server.preflightFallbackStart(ctx, config.ProviderFallback, sess)
	server.preflightFallbackStart(ctx, config.ProviderFallback, sess)

	persisted, err := server.sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	ts := session.ProviderTransitions(persisted)
	if len(ts) != 1 {
		t.Fatalf("transitions = %+v, want one", ts)
	}
	got := ts[0]
	if got.Source.Provider != "anthropic" || got.Target.Provider != "openai" || got.SourceOutcome != "skipped_usage_limit" || got.Reason == "" || !got.Terminal() {
		t.Fatalf("switch = %+v", got)
	}
	if got.ResetsAt == nil || !got.ResetsAt.Equal(resetsAt) {
		t.Fatalf("resets_at = %v, want %v", got.ResetsAt, resetsAt)
	}
	if events := usageSwitchStreamEvents(persisted, 0); len(events) != 1 || events[0].Type != "provider_transition" || events[0].Transition.ID != got.ID {
		t.Fatalf("stream events = %+v", events)
	}

	setClaudeTestUsage(t, 12, time.Now().Add(5*time.Hour))
	server.preflightFallbackStart(ctx, config.ProviderFallback, sess)
	if back := session.CurrentProviderTransition(sess); back.Target.Provider != "anthropic" || back.Reason != usageAvailableAgainReason || back.SourceOutcome != "" {
		t.Fatalf("return switch = %+v", back)
	}
}

func TestPreflightKeepsUnfinishedTransitionCurrent(t *testing.T) {
	server, _ := preflightTestServer(t, 100, time.Now().Add(3*time.Hour))
	sess := sessionForPreflight(t, server)
	pending, _ := session.NewProviderTransition("pending", session.ProviderEndpoint{Provider: "a"}, session.ProviderEndpoint{Provider: "b"}, "fallback", "compact_auto")
	session.PutProviderTransition(sess, pending)
	ctx, release, err := server.sessionManager.AcquireRun(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	server.preflightFallbackStart(ctx, config.ProviderFallback, sess)
	if got := session.CurrentProviderTransition(sess); got.ID != "pending" {
		t.Fatalf("current transition replaced by %+v", got)
	}
}

func directAgentTransitionParent(t *testing.T, server *Server) *session.Session {
	t.Helper()
	parent, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	parent.Metadata = map[string]interface{}{"docker_agent_id": "direct"}
	parent.AddUserMessage("test it")
	if err := server.sessionManager.Save(parent); err != nil {
		t.Fatal(err)
	}
	return parent
}

func childTransition(phase string, revision int) *session.ProviderTransition {
	return &session.ProviderTransition{
		Version: 1, ID: "child-switch", Cause: "fallback", Phase: phase, Revision: revision,
		Source: session.ProviderEndpoint{Provider: "openai_codex"}, Target: session.ProviderEndpoint{Provider: "google"},
		Timeline: &session.TransitionTimeline{AfterMessageID: "child-message", MessageCount: 9, Sequence: 4},
	}
}

func TestDirectAgentTransitionIsMirroredToParent(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	parent := directAgentTransitionParent(t, server)

	server.mirrorDirectAgentTransition(parent, ChatStreamEvent{Type: "provider_transition", Transition: childTransition("compacting", 2)})
	event := server.mirrorDirectAgentTransition(parent, ChatStreamEvent{Type: "provider_transition", Transition: childTransition("paused", 3)})
	server.mirrorDirectAgentTransition(parent, ChatStreamEvent{Type: "provider_transition", Transition: childTransition("compacting", 2)})

	stored, err := server.sessionManager.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	ts := session.ProviderTransitions(stored)
	if len(ts) != 1 || ts[0].Phase != "paused" || ts[0].Timeline.AfterMessageID != parent.Messages[0].ID {
		t.Fatalf("mirrored = %+v", ts)
	}
	if event.Transition.Revision != ts[0].Revision || event.Transition.Timeline.AfterMessageID != parent.Messages[0].ID {
		t.Fatalf("forwarded event = %+v", event.Transition)
	}

}

func TestPausedChildSwitchSummaryIsNotTheReply(t *testing.T) {
	summary := MessageResponse{Role: "assistant", Content: "switch summary", Metadata: map[string]interface{}{"context_compaction": true}}
	toolStep := MessageResponse{Role: "assistant", Content: "Checking.", ToolCalls: []ToolCallResponse{{ID: "call", Name: "bash", Input: json.RawMessage(`{}`)}}}
	toolResult := MessageResponse{Role: "tool", ToolResults: []ToolResultResponse{{ToolCallID: "call", Content: "ok"}}}
	note := MessageResponse{Role: "user", Content: "hurry", Metadata: map[string]interface{}{"injected_during_run": true}}
	for _, tc := range []struct {
		name     string
		messages []MessageResponse
		content  string
		stored   int
	}{
		{"request copied after the summary", []MessageResponse{
			{Role: "user", Content: "old"}, {Role: "assistant", Content: "old answer"}, {Role: "user", Content: "test it"}, summary, {Role: "user", Content: "test it"},
		}, "", 0},
		{"note copied after the summary", []MessageResponse{{Role: "user", Content: "test it"}, toolStep, toolResult, note, summary, note}, "Checking.", 2},
		{"previous answer", []MessageResponse{{Role: "user", Content: "old"}, {Role: "assistant", Content: "old answer"}, {Role: "user", Content: "test it"}}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
				if r.Method == stdhttp.MethodGet {
					_ = json.NewEncoder(w).Encode(SessionResponse{ID: "child", Status: "paused", Messages: tc.messages})
					return
				}
				_ = json.NewEncoder(w).Encode(ChatStreamEvent{Type: "provider_transition", Status: "paused", Transition: childTransition("paused", 3)})
			}))
			defer child.Close()
			resp, err := postLocalDockerAgentChatStream(context.Background(), child.Client(), child.URL+"/sessions/child/chat/stream", ChatRequest{Message: "test it"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp.Content != tc.content || resp.Status != "paused" {
				t.Fatalf("recovered = %q (%s), want %q", resp.Content, resp.Status, tc.content)
			}
			parent := &session.Session{}
			parent.AddUserMessage("test it")
			appendDirectAgentReply(parent, resp)
			if got := parent.Messages[1:]; len(got) != tc.stored {
				t.Fatalf("stored in the parent: %+v", got)
			}
			for _, m := range parent.Messages {
				if m.Content == "switch summary" {
					t.Fatalf("summary stored as an answer: %+v", parent.Messages)
				}
			}
		})
	}
}

func TestSuccessfulRequestLiftsShortQuotaBlock(t *testing.T) {
	const google, perMinute = string(config.ProviderGoogle), "Gemini error (429): Quota exceeded for quota metric 'requests per minute'"
	for _, tc := range []struct {
		name          string
		target        config.ProviderType
		failed        agent.ProviderTraceEvent
		completed     agent.ProviderTraceEvent
		keepsBlocking bool
	}{
		{"per-minute quota", config.ProviderFallback, agent.ProviderTraceEvent{Provider: google, Phase: "attempt_failed", Reason: perMinute}, agent.ProviderTraceEvent{Provider: google, Phase: "completed", Recovered: true}, false},
		{"plain 429", config.ProviderFallback, agent.ProviderTraceEvent{Provider: google, Phase: "attempt_failed", Reason: "429 Too Many Requests"}, agent.ProviderTraceEvent{Provider: google, Phase: "completed"}, false},
		{"provider without a chain", config.ProviderGoogle, agent.ProviderTraceEvent{Phase: "retry_layer_failed", Reason: perMinute}, agent.ProviderTraceEvent{Phase: "retry_layer_completed"}, false},
		{"spent plan", config.ProviderFallback, agent.ProviderTraceEvent{Provider: google, Phase: "attempt_failed", Reason: "insufficient_quota"}, agent.ProviderTraceEvent{Provider: google, Phase: "completed"}, true},
		{"other provider answered", config.ProviderFallback, agent.ProviderTraceEvent{Provider: google, Phase: "attempt_failed", Reason: perMinute}, agent.ProviderTraceEvent{Provider: "openai", Phase: "completed"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := newUnifiedAgentsTestServer(t)
			sess, err := server.sessionManager.Create("build")
			if err != nil {
				t.Fatal(err)
			}
			server.applyProviderTraceToSession(sess, tc.target, &tc.failed)
			until, blocked := server.quotaRegistry().BlockedUntil(google, time.Now())
			if !blocked || (tc.name != "spent plan" && time.Until(until) > quota.RateLimitBlock) {
				t.Fatalf("block after the failure = %v until %v", blocked, until)
			}
			server.applyProviderTraceToSession(sess, tc.target, &tc.completed)
			if _, blocked := server.quotaRegistry().BlockedUntil(google, time.Now()); blocked != tc.keepsBlocking {
				t.Fatalf("blocked after the response = %v, want %v", blocked, tc.keepsBlocking)
			}
		})
	}
}

func TestResumedRunReportsSwitchesAndPauses(t *testing.T) {
	for name, resume := range map[string]func(*testing.T, *Server, *session.Session){
		"answered question": func(t *testing.T, server *Server, sess *session.Session) {
			sess.SetStatus(session.StatusInputRequired)
			if err := server.sessionManager.Save(sess); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodPost, "/sessions/"+sess.ID+"/answer", strings.NewReader(`{"answer":"green"}`)))
			if rec.Code != stdhttp.StatusOK {
				t.Fatalf("answer = %d: %s", rec.Code, rec.Body.String())
			}
		},
		"external callback": func(t *testing.T, server *Server, sess *session.Session) {
			sess.SetStatus(session.StatusRunning)
			if err := server.sessionManager.Save(sess); err != nil {
				t.Fatal(err)
			}
			server.resumeSessionAfterExternalToolResult(sess.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, cfg := preflightTestServer(t, 100, time.Now().Add(3*time.Hour))
			upstream := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
				w.WriteHeader(stdhttp.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"type":"insufficient_quota","message":"insufficient_quota"}}`))
			}))
			defer upstream.Close()
			cfg.Providers[string(config.ProviderOpenAI)] = config.Provider{APIKey: "test-key", BaseURL: upstream.URL, ContextWindow: 1000000}
			cfg.Providers[string(config.ProviderOpenRouter)] = config.Provider{APIKey: "test-key", BaseURL: upstream.URL, ContextWindow: 1000000}
			chain := cfg.Providers[string(config.ProviderFallback)]
			chain.FallbackChainNodes = append(chain.FallbackChainNodes, config.FallbackChainNode{Provider: string(config.ProviderOpenRouter), Model: "last-model"})
			cfg.Providers[string(config.ProviderFallback)] = chain

			sess := sessionForPreflight(t, server)
			sess.AddUserMessage("paint it")
			sess.AddAssistantMessage("Which color?", nil)
			events, unsubscribe := server.SubscribeSessionEvents(sess.ID)
			defer unsubscribe()
			resume(t, server, sess)

			var skipped, paused bool
			for deadline := time.After(10 * time.Second); ; {
				var event ChatStreamEvent
				select {
				case event = <-events:
				case <-deadline:
					t.Fatalf("no terminal event: skipped=%v paused=%v", skipped, paused)
				}
				if event.Type == "provider_transition" {
					skipped = skipped || event.Transition.SourceOutcome == "skipped_usage_limit"
					paused = paused || event.Transition.Phase == "paused"
				}
				if event.Type != "error" {
					continue
				}
				if !skipped || !paused || event.Status != string(session.StatusPaused) {
					t.Fatalf("skipped=%v paused=%v terminal=%s %s", skipped, paused, event.Status, event.Error)
				}
				break
			}
			waitForBackgroundRunDone(t, server, sess.ID)
			stored, err := server.sessionManager.Get(sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Status != session.StatusPaused {
				t.Fatalf("status = %s, want paused", stored.Status)
			}
			if last := stored.Messages[len(stored.Messages)-1]; strings.Contains(last.Content, "insufficient_quota") {
				t.Fatalf("pause stored as a failed request: %q", last.Content)
			}
		})
	}
}

func TestPausedRunNeverStaysRunning(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	sess.SetStatus(session.StatusRunning)
	if server.publishPausedRun(sess, context.Canceled) {
		t.Fatal("cancellation handled as a paused transition")
	}
	if !server.publishPausedRun(sess, fmt.Errorf("%w: earlier pause", agent.ErrTransitionPaused)) {
		t.Fatal("paused transition not handled")
	}
	stored, err := server.sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != session.StatusPaused {
		t.Fatalf("status = %s, want paused", stored.Status)
	}
}

func TestInterruptedDirectAgentTransitionDoesNotBlockParent(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	parent := directAgentTransitionParent(t, server)
	server.mirrorDirectAgentTransition(parent, ChatStreamEvent{Transition: childTransition("continuing", 2)})

	if settled := server.settleDirectAgentTransition(parent, context.Canceled); settled == nil || !settled.Settleable() {
		t.Fatalf("settled = %+v", settled)
	}
	if err := server.settlePausedTransition(parent, "closed by a new user message"); err != nil {
		t.Fatal(err)
	}
	if err := pendingDeliveryBlocked(parent); err != nil {
		t.Fatalf("parent stays blocked: %v", err)
	}
}

// The parent reads the child's NDJSON response, so a switch made before the first
// request must be in that response and not only on the SSE channel.
func TestChatStreamReportsUsageSwitch(t *testing.T) {
	resetsAt := time.Now().Add(3 * time.Hour)
	server, cfg := preflightTestServer(t, 100, resetsAt)
	upstream := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
		w.WriteHeader(stdhttp.StatusBadRequest)
	}))
	defer upstream.Close()
	cfg.Providers[string(config.ProviderOpenAI)] = config.Provider{APIKey: "test-key", BaseURL: upstream.URL, ContextWindow: 1000000}
	sess := sessionForPreflight(t, server)

	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodPost, "/sessions/"+sess.ID+"/chat/stream", strings.NewReader(`{"message":"hello"}`)))

	for _, line := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n") {
		var event ChatStreamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		if event.Type == "provider_transition" && event.Transition.SourceOutcome == "skipped_usage_limit" {
			return
		}
	}
	t.Fatalf("no usage switch in the stream: %s", rec.Body.String())
}
