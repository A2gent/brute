package http

import (
	"context"
	"maps"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/claudecli"
	"github.com/A2gent/brute/internal/llm/fallback"
)

func setClaudeTestUsage(t *testing.T, usedPercent int, resetsAt time.Time) {
	t.Helper()
	cache := `{"rate_limits":{"five_hour":{"used_percentage":` +
		strconv.Itoa(usedPercent) + `,"resets_at":` + strconv.FormatInt(resetsAt.Unix(), 10) + `}}}`
	writeAnthropicRateLimitCache(t, os.Getenv(claudeRateLimitsCachePathEnv), cache, time.Now())
}

// fallback_progress only moves forward, so without this a session that left node 0
// because of usage stayed on the weaker node after the limit reset.
func TestPreflightReturnsToUsageSkippedNodeAfterReset(t *testing.T) {
	server, _ := preflightTestServer(t, 100, time.Now().Add(3*time.Hour))
	sess := sessionForPreflight(t, server)
	ctx, release, err := server.sessionManager.AcquireRun(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	server.preflightFallbackStart(ctx, config.ProviderFallback, sess)
	persisted, err := server.sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionFallbackUsageSkipped(persisted, config.ProviderFallback); len(got) != 1 || got[0] != 0 {
		t.Fatalf("persisted usage-skipped nodes = %v, want [0]", got)
	}

	server.preflightFallbackStart(ctx, config.ProviderFallback, persisted)
	if got := sessionFallbackStartIndex(persisted, config.ProviderFallback); got != 1 {
		t.Fatalf("fallback start = %d, want 1 while Claude is still exhausted", got)
	}

	setClaudeTestUsage(t, 12, time.Now().Add(5*time.Hour))
	server.preflightFallbackStart(ctx, config.ProviderFallback, persisted)
	if got := sessionFallbackStartIndex(persisted, config.ProviderFallback); got != 0 {
		t.Fatalf("fallback start = %d, want 0 after the Claude limit reset", got)
	}
	if got := sessionFallbackUsageSkipped(persisted, config.ProviderFallback); len(got) != 0 {
		t.Fatalf("usage-skipped nodes = %v, want none after the return", got)
	}
}

// A node left because requests failed must stay left: going back would repeat the
// failing request and a provider transition on every turn.
func TestPreflightDoesNotReturnToNodeLeftAfterRequestErrors(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	sess := sessionForPreflight(t, server)
	server.applyProviderTraceToSession(sess, config.ProviderFallback, &agent.ProviderTraceEvent{
		Provider: string(config.ProviderAnthropic), Phase: "switching_provider", NodeIndex: 1, TotalNodes: 2, Reason: "upstream returned (500)",
	})

	server.preflightFallbackStart(context.Background(), config.ProviderFallback, sess)

	if got := sessionFallbackStartIndex(sess, config.ProviderFallback); got != 1 {
		t.Fatalf("fallback start = %d, want 1 (node 0 failed, it was not out of usage)", got)
	}
}

// The in-request skipper leaves a node mid-run; the next run start must know why.
func TestPreflightReturnsToNodeSkippedMidRun(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	sess := sessionForPreflight(t, server)
	server.applyProviderTraceToSession(sess, config.ProviderFallback, &agent.ProviderTraceEvent{
		Provider: string(config.ProviderAnthropic), Phase: "skipped_usage_limit", NodeIndex: 1, TotalNodes: 2, Reason: "Claude 5h",
	})
	setSessionFallbackStartIndex(sess, config.ProviderFallback, 1)

	server.preflightFallbackStart(context.Background(), config.ProviderFallback, sess)

	if got := sessionFallbackStartIndex(sess, config.ProviderFallback); got != 0 {
		t.Fatalf("fallback start = %d, want 0 (Claude has usage again)", got)
	}
}

// An unreadable usage source is not evidence of a reset.
func TestPreflightDoesNotReturnWhenUsageIsUnknown(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	sess := sessionForPreflight(t, server)
	recordSessionFallbackUsageSkip(sess, config.ProviderFallback, 0)
	setSessionFallbackStartIndex(sess, config.ProviderFallback, 1)
	if err := os.Remove(os.Getenv(claudeRateLimitsCachePathEnv)); err != nil {
		t.Fatal(err)
	}

	server.preflightFallbackStart(context.Background(), config.ProviderFallback, sess)

	if got := sessionFallbackStartIndex(sess, config.ProviderFallback); got != 1 {
		t.Fatalf("fallback start = %d, want 1 while Claude usage cannot be read", got)
	}
}

func seedClaudeCLIUsage(t *testing.T, server *Server, usedPercent int, fetchedAt time.Time) string {
	t.Helper()
	key := claudeCLIUsageCacheKey(server.claudecliOptionsForRef(string(config.ProviderAnthropic)))
	claudeUsage.mu.Lock()
	claudeUsage.entries[key] = claudeCLIUsageEntry{windows: []claudecli.UsageWindow{{UsedPercent: usedPercent, ResetText: "3pm"}}, fetchedAt: fetchedAt}
	claudeUsage.mu.Unlock()
	t.Cleanup(func() { claudeUsage.invalidate(key) })
	return key
}

func claudeCLIUsageCached(key string) bool {
	claudeUsage.mu.Lock()
	defer claudeUsage.mu.Unlock()
	_, ok := claudeUsage.entries[key]
	return ok
}

// Claude CLI bars carry no reset timestamp, so the reset is only seen when the cached
// snapshot expires. Both the chain skipper and the router filter must then let it through.
func TestExhaustedClaudeIsUsableAgainOnceCachedUsageExpires(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	rule := config.RouterRule{Match: "coding", Provider: string(config.ProviderAnthropic)}
	node := fallback.Node{Name: string(config.ProviderAnthropic)}

	seedClaudeCLIUsage(t, server, 100, time.Now())
	if skip, _, _ := server.fallbackNodeUsageSkip(context.Background(), node); !skip {
		t.Fatal("chain skipper must skip Claude while the cached usage says exhausted")
	}
	if verdict := server.routingRuleUsageVerdict(context.Background(), server.newUsageProbe(), rule, nil); !verdict.skip {
		t.Fatal("router must skip the Claude rule while the cached usage says exhausted")
	}

	seedClaudeCLIUsage(t, server, 100, time.Now().Add(-claudeCLIUsageCacheTTL-time.Second))
	if skip, reason, _ := server.fallbackNodeUsageSkip(context.Background(), node); skip {
		t.Fatalf("chain skipper still skips Claude after the snapshot expired: %s", reason)
	}
	if verdict := server.routingRuleUsageVerdict(context.Background(), server.newUsageProbe(), rule, nil); verdict.skip {
		t.Fatalf("router still skips the Claude rule after the snapshot expired: %s", verdict.reason)
	}
}

// A request that fails with a usage-limit error proves the cached "fine" snapshot wrong.
func TestUsageLimitFailureDropsCachedUsage(t *testing.T) {
	server, _ := preflightTestServer(t, 100, time.Now().Add(3*time.Hour))
	sess := sessionForPreflight(t, server)
	node := fallback.Node{Name: string(config.ProviderAnthropic)}
	key := seedClaudeCLIUsage(t, server, 10, time.Now())
	if skip, _, _ := server.fallbackNodeUsageSkip(context.Background(), node); skip {
		t.Fatal("precondition: the cached snapshot says Claude is fine")
	}

	server.applyProviderTraceToSession(sess, config.ProviderAnthropic, &agent.ProviderTraceEvent{Phase: "retry_layer_failed", Reason: "read tcp: connection reset by peer"})
	if !claudeCLIUsageCached(key) {
		t.Fatal("a network failure must not drop the cached usage")
	}

	server.applyProviderTraceToSession(sess, config.ProviderAnthropic, &agent.ProviderTraceEvent{Phase: "retry_layer_failed", Reason: "You've hit your session limit"})
	if claudeCLIUsageCached(key) {
		t.Fatal("a usage-limit failure must drop the cached usage")
	}
	if skip, _, _ := server.fallbackNodeUsageSkip(context.Background(), node); !skip {
		t.Fatal("the next probe must read fresh usage and skip the exhausted provider")
	}

	key = seedClaudeCLIUsage(t, server, 10, time.Now())
	server.applyProviderTraceToSession(sess, config.ProviderFallback, &agent.ProviderTraceEvent{Provider: string(config.ProviderAnthropic), Phase: "attempt_failed", NodeIndex: 1, Reason: "insufficient quota"})
	if claudeCLIUsageCached(key) {
		t.Fatal("a usage-limit failure of a chain node must drop that node's cached usage")
	}
}

// A probe cut off by its budget falls back to the statusLine file, which can be hours
// old. Treating that as a fresh "fine" would bring a session back to an exhausted node.
func TestCutOffUsageProbeIsUnknown(t *testing.T) {
	server, _ := preflightTestServer(t, 12, time.Now().Add(3*time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if verdict := server.providerUsageVerdict(ctx, string(config.ProviderAnthropic), ""); verdict.known || verdict.skip {
		t.Fatalf("verdict = %+v, want unknown for a cut-off probe", verdict)
	}
}

// Auxiliary callers run the preflight on a snapshot that copies only the top level of
// Metadata; the live session must keep its node.
func TestPreflightOnSnapshotKeepsLiveSessionNode(t *testing.T) {
	server, _ := preflightTestServer(t, 100, time.Now().Add(3*time.Hour))
	live := sessionForPreflight(t, server)
	setSessionFallbackStartIndex(live, config.ProviderFallback, 0)
	snapshot := *live
	snapshot.Metadata = maps.Clone(live.Metadata)

	server.preflightFallbackStart(context.Background(), config.ProviderFallback, &snapshot)

	if got := sessionFallbackStartIndex(&snapshot, config.ProviderFallback); got != 1 {
		t.Fatalf("snapshot fallback start = %d, want 1", got)
	}
	if got := sessionFallbackStartIndex(live, config.ProviderFallback); got != 0 {
		t.Fatalf("live fallback start = %d, want 0 (the snapshot must not write through)", got)
	}
	if got := sessionFallbackUsageSkipped(live, config.ProviderFallback); len(got) != 0 {
		t.Fatalf("live usage-skipped nodes = %v, want none", got)
	}
}
