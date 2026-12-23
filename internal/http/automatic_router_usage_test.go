package http

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
)

// routerUsageTestServer routes "coding" to Claude and "docs" to OpenAI. Claude usage is
// stubbed through the statusLine cache; OpenAI exposes no usage, so it is always usable.
// The router model endpoint is unreachable: a test that needs a classification gets the
// default-rule fallback instead of a live LLM call.
func routerUsageTestServer(t *testing.T, usedPercent int, resetsAt time.Time) *Server {
	t.Helper()
	server, cfg := preflightTestServer(t, usedPercent, resetsAt)
	cfg.LLMRetries = 0
	cfg.Providers[string(config.ProviderOpenAICodex)] = config.Provider{APIKey: "test-key", BaseURL: "http://127.0.0.1:1", Model: "gpt-5.6-codex"}
	cfg.Providers[string(config.ProviderAutoRouter)] = config.Provider{
		RouterProvider: string(config.ProviderOpenAICodex),
		RouterModel:    "gpt-5.6-codex",
		RouterRules: []config.RouterRule{
			{Match: "coding", Provider: string(config.ProviderAnthropic), Model: "claude-opus-4-8"},
			{Match: "docs", Provider: string(config.ProviderOpenAI), Model: "gpt-5.5"},
		},
	}
	return server
}

func routedSession(rule string, provider config.ProviderType, model string) *session.Session {
	sess := session.New("build")
	sess.Metadata["routed_provider"] = string(provider)
	sess.Metadata["routed_model"] = model
	sess.Metadata["routed_rule"] = rule
	sess.Metadata["routed_reason"] = "initial decision"
	return sess
}

// The reported bug: automatic_router picked anthropic/opus while Anthropic was out of tokens.
func TestAutoRouterSkipsRuleWhoseProviderIsOutOfUsage(t *testing.T) {
	server := routerUsageTestServer(t, 100, time.Now().Add(3*time.Hour))

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "fix tests", session.New("build"))
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.ProviderType != config.ProviderOpenAI || target.RoutingRule != "docs" {
		t.Fatalf("target = %s rule %q, want the usable openai rule", target.ProviderType, target.RoutingRule)
	}
	if !strings.Contains(target.RoutingReason, "skipped out-of-usage rules") || !strings.Contains(target.RoutingReason, "coding") {
		t.Fatalf("routing reason does not explain the skipped rule: %q", target.RoutingReason)
	}
}

func TestAutoRouterReroutesStickySessionWhenItsProviderRunsOut(t *testing.T) {
	server := routerUsageTestServer(t, 100, time.Now().Add(3*time.Hour))
	sess := routedSession("coding", config.ProviderAnthropic, "claude-opus-4-8")
	sess.Metadata["last_response_id"] = "resp_from_previous_provider"

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "", sess)
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.ProviderType != config.ProviderOpenAI || target.RoutingRule != "docs" {
		t.Fatalf("target = %s rule %q, want a re-route to the usable openai rule", target.ProviderType, target.RoutingRule)
	}
	if _, stale := sess.Metadata["last_response_id"]; stale {
		t.Fatal("response ID of the previous provider must not reach the new one")
	}

	setSessionRoutedProviderAndModel(sess, config.ProviderAutoRouter, target.ProviderType, target.Model, target.RoutingRule, target.RoutingReason)
	rules, _ := server.normalizeAndValidateRouterRules(server.config.Providers[string(config.ProviderAutoRouter)].RouterRules)
	if sticky, _ := stickyRoutingRule(sess, rules); sticky == nil || sticky.Match != "docs" {
		t.Fatalf("the new route must become the sticky one, got %+v", sticky)
	}
}

func TestAutoRouterRecordsUsageReroute(t *testing.T) {
	resetsAt := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	server := routerUsageTestServer(t, 100, resetsAt)
	sess := routedSession("coding", config.ProviderAnthropic, "claude-opus-4-8")
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	ctx, release, err := server.sessionManager.AcquireRun(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := server.resolveExecutionTarget(ctx, config.ProviderAutoRouter, "", "", sess); err != nil {
		t.Fatal(err)
	}
	got := session.CurrentProviderTransition(sess)
	if got == nil || got.Source.Model != "claude-opus-4-8" || got.Target.Provider != string(config.ProviderOpenAI) || got.Target.Model != "gpt-5.5" || got.ResetsAt == nil || !got.ResetsAt.Equal(resetsAt) {
		t.Fatalf("re-route switch = %+v", got)
	}
}

// The setting off restores the behaviour before usage skipping: the route stays on the
// exhausted provider, which then reports its own limit error.
func TestAutoRouterIgnoresUsageWhenSkippingIsTurnedOff(t *testing.T) {
	server := routerUsageTestServer(t, 100, time.Now().Add(3*time.Hour))
	autoCfg := server.config.Providers[string(config.ProviderAutoRouter)]
	autoCfg.RouterIgnoreUsage = true
	server.config.Providers[string(config.ProviderAutoRouter)] = autoCfg
	sess := routedSession("coding", config.ProviderAnthropic, "claude-opus-4-8")

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "", sess)
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.ProviderType != config.ProviderAnthropic || target.RoutingRule != "coding" {
		t.Fatalf("target = %s rule %q, want the sticky anthropic rule", target.ProviderType, target.RoutingRule)
	}
	if strings.Contains(target.RoutingReason, "out-of-usage") {
		t.Fatalf("usage must not be checked: %q", target.RoutingReason)
	}
}

// Reset direction: an exhausted window whose reset time passed no longer blocks the rule.
func TestAutoRouterKeepsStickyRouteAfterLimitReset(t *testing.T) {
	server := routerUsageTestServer(t, 100, time.Now().Add(-time.Minute))
	sess := routedSession("coding", config.ProviderAnthropic, "claude-opus-4-8")

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "", sess)
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.ProviderType != config.ProviderAnthropic || target.RoutingRule != "coding" {
		t.Fatalf("target = %s rule %q, want the sticky anthropic rule after its reset", target.ProviderType, target.RoutingRule)
	}
}

// With nothing usable the router decides as before and the provider reports its own error.
func TestAutoRouterKeepsOldBehaviourWhenEveryRuleIsOutOfUsage(t *testing.T) {
	server := routerUsageTestServer(t, 100, time.Now().Add(3*time.Hour))
	workPath := filepath.Join(t.TempDir(), "claude-work")
	if err := os.WriteFile(workPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	server.config.Providers["anthropic:work"] = config.Provider{Name: "anthropic:work", BinaryPath: workPath}
	autoCfg := server.config.Providers[string(config.ProviderAutoRouter)]
	autoCfg.RouterRules[1] = config.RouterRule{Match: "docs", Provider: "anthropic:work", Model: "claude-sonnet-4-6"}
	server.config.Providers[string(config.ProviderAutoRouter)] = autoCfg

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "fix tests", session.New("build"))
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.RoutingRule != "coding" || !strings.Contains(target.RoutingReason, "default rule fallback") {
		t.Fatalf("rule %q reason %q, want the unfiltered decision over all rules", target.RoutingRule, target.RoutingReason)
	}

	sticky := routedSession("docs", "anthropic:work", "claude-sonnet-4-6")
	target, err = server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "next", sticky)
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.RoutingRule != "docs" {
		t.Fatalf("rule %q, want the sticky rule kept when no rule is usable", target.RoutingRule)
	}
}

// A chain target is unusable only when every node is; one exhausted node is the chain's job.
func TestAutoRouterKeepsChainRuleWithOneUsableNode(t *testing.T) {
	server := routerUsageTestServer(t, 100, time.Now().Add(3*time.Hour))
	autoCfg := server.config.Providers[string(config.ProviderAutoRouter)]
	autoCfg.RouterRules[0] = config.RouterRule{Match: "coding", Provider: string(config.ProviderFallback)}
	server.config.Providers[string(config.ProviderAutoRouter)] = autoCfg
	sess := routedSession("coding", config.ProviderFallback, "")

	target, err := server.resolveExecutionTarget(context.Background(), config.ProviderAutoRouter, "", "", sess)
	if err != nil {
		t.Fatalf("resolveExecutionTarget failed: %v", err)
	}
	if target.ProviderType != config.ProviderFallback || target.RoutingRule != "coding" {
		t.Fatalf("target = %s rule %q, want the chain rule kept", target.ProviderType, target.RoutingRule)
	}
	if got := sessionFallbackStartIndex(sess, config.ProviderFallback); got != 1 {
		t.Fatalf("fallback start = %d, want 1 (past the exhausted Claude node)", got)
	}
}
