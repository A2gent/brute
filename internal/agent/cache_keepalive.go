package agent

import (
	"context"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/promptcache"
	"github.com/A2gent/brute/internal/session"
)

// WHY: 16 is the smallest max_output_tokens the Responses API accepts.
const cacheKeepalivePingMaxTokens = 16

// cacheKeepalive replays the last LLM request while a tool batch runs, so the
// provider prompt cache does not expire before the next real request.
type cacheKeepalive struct {
	cancel context.CancelFunc
	done   chan struct{}
	pings  int
	spend  llm.TokenUsage
}

func (a *Agent) promptCachePolicy(provider, model string, observedTTL time.Duration) (promptcache.Policy, bool) {
	if a.config.PromptCachePolicy != nil {
		return a.config.PromptCachePolicy(provider, model, observedTTL)
	}
	return promptcache.PolicyFor(provider, model, "", observedTTL)
}

// canPingCache limits replays to stateless requests Brute sends itself.
// WHY: a replay with previous_response_id or a provider session cursor would
// fork or advance provider-side conversation state.
func (a *Agent) canPingCache(request *llm.ChatRequest, provider, model string) bool {
	return request != nil && promptcache.SupportsPing(provider, model) &&
		!a.config.UsePreviousResponse && !a.config.UseProviderSession &&
		request.PreviousResponseID == "" && request.ProviderSessionCursor == ""
}

func (a *Agent) beginCacheKeepalive(ctx, toolCtx context.Context, sess *session.Session, request *llm.ChatRequest) (context.Context, *cacheKeepalive) {
	provider, model := a.config.Provider, a.config.Model
	if served, _ := sess.Metadata[metadataLastLLMProvider].(string); strings.TrimSpace(served) != "" {
		provider = served
		model, _ = sess.Metadata[metadataLastLLMModel].(string)
	}
	policy, ok := a.promptCachePolicy(provider, model, promptcache.ObservedTTL(sess.Metadata))
	if !ok || !policy.KeepWarm() {
		return toolCtx, nil
	}
	if !a.canPingCache(request, provider, model) {
		// No replay possible: blocking tools return early instead, and the
		// model's re-poll is the request that refreshes the cache.
		return promptcache.WithWait(toolCtx, promptcache.Wait{SessionID: sess.ID, Policy: policy}), nil
	}
	if metadataFloat(sess.Metadata, metadataLastLLMCachedInputTokens) <= 0 {
		return toolCtx, nil
	}
	requestAt, _ := sess.Metadata[metadataLastLLMRequestAt].(string)
	lastRequestAt, err := time.Parse(time.RFC3339Nano, requestAt)
	if err != nil {
		return toolCtx, nil
	}
	first := time.Until(lastRequestAt.Add(policy.Slice()))
	if first <= 0 {
		return toolCtx, nil
	}

	pingCtx, cancel := context.WithCancel(ctx)
	keepalive := &cacheKeepalive{cancel: cancel, done: make(chan struct{})}
	go a.runCacheKeepalive(pingCtx, sess.ID, request, policy, first, keepalive)
	return toolCtx, keepalive
}

func (a *Agent) runCacheKeepalive(ctx context.Context, sessionID string, request *llm.ChatRequest, policy promptcache.Policy, first time.Duration, keepalive *cacheKeepalive) {
	defer close(keepalive.done)
	timer := time.NewTimer(first)
	defer timer.Stop()
	for keepalive.pings < promptcache.MaxRefreshes {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		usage, err := a.pingCache(ctx, request)
		if err == nil {
			keepalive.pings++
			keepalive.spend.InputTokens += usage.InputTokens
			keepalive.spend.OutputTokens += usage.OutputTokens
			keepalive.spend.CachedInputTokens += usage.CachedInputTokens
			keepalive.spend.ReasoningTokens += usage.ReasoningTokens
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logging.Warn("Prompt cache keepalive stopped: session=%s err=%v", sessionID, err)
			return
		}
		if usage.InputTokens > 0 && usage.CachedInputTokens == 0 {
			logging.Warn("Prompt cache keepalive stopped: session=%s ping missed the cache", sessionID)
			return
		}
		logging.Debug("Prompt cache keepalive ping %d/%d: session=%s input=%d cached=%d output=%d",
			keepalive.pings, promptcache.MaxRefreshes, sessionID, usage.InputTokens, usage.CachedInputTokens, usage.OutputTokens)
		timer.Reset(policy.Slice())
	}
}

func (a *Agent) pingCache(ctx context.Context, request *llm.ChatRequest) (llm.TokenUsage, error) {
	ping := *request
	ping.MaxTokens = cacheKeepalivePingMaxTokens
	ping.Store = false
	response, err := a.llmClient.Chat(ctx, &ping)
	if err != nil || response == nil {
		return llm.TokenUsage{}, err
	}
	return response.Usage, nil
}

// finishCacheKeepalive joins the pinger before the loop touches the session
// again and books ping spend so session cost stays honest.
// WHY: pings bypass addTokenUsageMetadata, which would overwrite the context
// occupancy used for auto-compaction with the ping's usage.
func (a *Agent) finishCacheKeepalive(sess *session.Session, keepalive *cacheKeepalive, total *llm.TokenUsage) {
	if keepalive == nil {
		return
	}
	keepalive.cancel()
	<-keepalive.done
	spend := keepalive.spend
	if spend == (llm.TokenUsage{}) {
		return
	}
	for key, value := range map[string]int{
		metadataBilledInputTokens:       spend.InputTokens,
		metadataBilledCachedInputTokens: spend.CachedInputTokens,
		metadataTotalOutputTokens:       spend.OutputTokens,
		metadataTotalCachedTokens:       spend.CachedInputTokens,
		metadataTotalReasoningTokens:    spend.ReasoningTokens,
	} {
		if value > 0 {
			metadataSetFloat(sess, key, metadataFloat(sess.Metadata, key)+float64(value))
		}
	}
	total.InputTokens += spend.InputTokens
	total.OutputTokens += spend.OutputTokens
	total.CachedInputTokens += spend.CachedInputTokens
	total.ReasoningTokens += spend.ReasoningTokens
}
