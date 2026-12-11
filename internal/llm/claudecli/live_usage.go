package claudecli

import "github.com/A2gent/brute/internal/llm"

// liveUsage sums usage over the internal model calls of one CLI turn, so
// mid-turn usage events have the same shape as the aggregate in the final result.
type liveUsage struct {
	done      llm.TokenUsage
	current   llm.TokenUsage
	messageID string
	emitted   llm.TokenUsage
}

func (u *liveUsage) startMessage(id string) {
	u.done.InputTokens += u.current.InputTokens
	u.done.OutputTokens += u.current.OutputTokens
	u.done.CachedInputTokens += u.current.CachedInputTokens
	u.done.ReasoningTokens += u.current.ReasoningTokens
	u.current = llm.TokenUsage{}
	u.messageID = id
}

func (u *liveUsage) observe(next llm.TokenUsage) {
	output := u.current.OutputTokens
	u.current = mergeUsage(u.current, next)
	// WHY: assistant envelopes repeat the message_start usage, whose output
	// count is stale once message_delta reported the real one.
	if u.current.OutputTokens < output {
		u.current.OutputTokens = output
	}
}

func (u *liveUsage) total(contextTokens int) llm.TokenUsage {
	return llm.TokenUsage{
		ContextTokens:     contextTokens,
		InputTokens:       u.done.InputTokens + u.current.InputTokens,
		OutputTokens:      u.done.OutputTokens + u.current.OutputTokens,
		CachedInputTokens: u.done.CachedInputTokens + u.current.CachedInputTokens,
		ReasoningTokens:   u.done.ReasoningTokens + u.current.ReasoningTokens,
	}
}

func (p *streamProcessor) emitLiveUsage() error {
	total := p.live.total(p.usage.ContextTokens)
	if total == p.live.emitted {
		return nil
	}
	p.live.emitted = total
	return p.emit(llm.StreamEvent{Type: llm.StreamEventUsage, Usage: total})
}
