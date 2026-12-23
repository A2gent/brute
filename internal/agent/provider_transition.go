package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/fallback"
	"github.com/A2gent/brute/internal/llm/quota"
	"github.com/A2gent/brute/internal/session"
	"github.com/google/uuid"
)

var ErrTransitionPaused = errors.New("provider transition paused")

const transitionContinuationPrompt = session.TransitionContinuationPrompt

func cloneTransitionSession(sess *session.Session) *session.Session {
	data, _ := json.Marshal(sess)
	var copy session.Session
	_ = json.Unmarshal(data, &copy)
	return &copy
}
func (a *Agent) saveTransition(sess *session.Session, t *session.ProviderTransition, onEvent func(Event)) error {
	session.PutProviderTransition(sess, t)
	if err := a.sessionManager.Save(sess); err != nil {
		return fmt.Errorf("persist transition: %w", err)
	}
	if onEvent != nil {
		snapshot := session.CurrentProviderTransition(sess)
		onEvent(Event{Type: EventProviderTransition, Transition: snapshot})
	}
	return nil
}
func (a *Agent) pauseTransition(sess *session.Session, t *session.ProviderTransition, err error, onEvent func(Event)) error {
	previousPhase := t.Phase
	t.Phase = "paused"
	t.Error = err.Error()
	if previousPhase == "continuing" {
		t.Error = "continuation interrupted: " + t.Error
		t.TargetOutcome = "failed"
	}
	sess.SetStatus(session.StatusPaused)
	if saveErr := a.saveTransition(sess, t, onEvent); saveErr != nil {
		return fmt.Errorf("%w: %v; %v", ErrTransitionPaused, err, saveErr)
	}
	return fmt.Errorf("%w: %v", ErrTransitionPaused, err)
}
func (a *Agent) requestFallbackTransition(sess *session.Session, next *fallback.TransitionRequired, onEvent func(Event)) error {
	if previous := session.CurrentProviderTransition(sess); previous != nil && !previous.Terminal() {
		previous.Phase = "completed"
		previous.TargetOutcome = next.SourceOutcome
		previous.Error = "target did not respond successfully; another transition required"
		if err := a.saveTransition(sess, previous, onEvent); err != nil {
			return err
		}
	}
	t, err := session.NewProviderTransition(uuid.NewString(), session.ProviderEndpoint{Provider: next.Source.Name, Model: next.Source.Model}, session.ProviderEndpoint{Provider: next.Target.Name, Model: next.Target.Model}, "fallback", fallbackTransitionMode(a.config.TransitionMode))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTransitionPaused, err)
	}
	t.Reason = shortTransitionReason(next.Reason)
	t.ResetsAt = transitionResetsAt(next)
	t.SourceOutcome = next.SourceOutcome
	t.RetryCount = &next.RetryCount
	t.FallbackIndex = next.Index
	// Normalized so fallback_progress cannot grow two keys for one chain: the index
	// helpers key by NormalizeProviderRef, and the raw metadata string may differ.
	if chain, _ := sess.Metadata["provider"].(string); chain != "" {
		t.ChainProvider = config.NormalizeProviderRef(chain)
	}
	// A session that failed on its very first request has no completed work to
	// summarize. Compacting then only adds a summary message and a rewrite of the
	// pending prompt, so keep the context as-is and just rebuild the request.
	// `confirm` mode approves into the same compaction, so it needs this too.
	// linked_session keeps its strategy: that mode deliberately forks a new session.
	if (t.Mode == "compact_auto" || t.Mode == "confirm") && !hasCompletedWork(a.getActiveConversationMessages(sess)) {
		t.ContextStrategy = "current"
		t.Compaction.Outcome = "skipped"
	}
	return a.saveTransition(sess, t, onEvent)
}

func transitionResetsAt(next *fallback.TransitionRequired) *time.Time {
	resetsAt := next.ResetsAt
	if resetsAt.IsZero() && fallback.IsSpentPlanError(next.Reason) {
		resetsAt, _ = quota.ParseLimit(next.Reason, time.Now())
	}
	if resetsAt.IsZero() {
		return nil
	}
	resetsAt = resetsAt.UTC()
	return &resetsAt
}

// nextNodeAfterSummaryLimit returns the switch to make when the target itself has no
// quota for the summary. WHY: a summary runs no tools and leaves the original context
// intact, so moving on is safe, while a pause ignored later nodes that could still serve.
func (a *Agent) nextNodeAfterSummaryLimit(t *session.ProviderTransition, err error) *fallback.TransitionRequired {
	chain, ok := a.llmClient.(*fallback.Client)
	if !ok || t.Cause != "fallback" {
		return nil
	}
	source, _ := chain.NodeAt(t.FallbackIndex)
	target, exists := chain.NodeAt(t.FallbackIndex + 1)
	if !exists || source.Name != t.Target.Provider || source.Model != t.Target.Model {
		return nil
	}
	return &fallback.TransitionRequired{Source: source, Target: target, Index: t.FallbackIndex + 1, Reason: err.Error(), SourceOutcome: "failed"}
}

// A failed provider cannot wait for a human: confirm would stall the chain, so
// fallback hops compact and continue automatically. Manual switches keep confirm.
func fallbackTransitionMode(mode string) string {
	if mode == "" || mode == "confirm" {
		return "compact_auto"
	}
	return mode
}

const maxTransitionReasonLen = 300

// CLI providers echo the whole system prompt inside their error text; the card
// only needs the error itself.
func shortTransitionReason(reason string) string {
	if i := strings.Index(reason, "You are running through"); i > 0 {
		reason = reason[:i]
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if len(reason) > maxTransitionReasonLen {
		reason = reason[:maxTransitionReasonLen] + "..."
	}
	return reason
}

// hasCompletedWork reports whether the active context holds anything worth
// summarizing: assistant text, tool calls or tool results. Metadata-only assistant
// messages (failure notices, empty-response retries) carry no work, and treating
// them as such would still trigger a summarizer round-trip over nothing.
func hasCompletedWork(messages []session.Message) bool {
	for _, msg := range messages {
		if msg.Role == "user" {
			continue
		}
		if strings.TrimSpace(msg.Content) != "" || len(msg.ToolCalls) > 0 || len(msg.ToolResults) > 0 || len(msg.Images) > 0 {
			return true
		}
	}
	return false
}

// transitionBoundary runs only between complete tool batches, never in a provider
// callback. All mutations activating a new context are committed together.
func (a *Agent) transitionBoundary(ctx context.Context, sess *session.Session, onEvent func(Event)) error {
	t := session.CurrentProviderTransition(sess)
	if t == nil || t.Terminal() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return a.pauseTransition(sess, t, err, onEvent)
	}
	if t.Confirmation == "pending" {
		sess.SetStatus(session.StatusInputRequired)
		if err := a.saveTransition(sess, t, onEvent); err != nil {
			return err
		}
		return ErrTransitionPaused
	}
	if t.Phase == "paused" {
		return fmt.Errorf("%w: %s", ErrTransitionPaused, t.Error)
	}
	if t.Phase == "continuing" && a.activeTransitionID == t.ID {
		return nil
	}
	if t.Phase == "compacting" || t.Phase == "continuing" {
		return a.pauseTransition(sess, t, errors.New(t.Phase+" interrupted; explicit recovery required"), onEvent)
	}
	var target llm.Client
	window := a.config.ContextWindow
	var err error
	if a.config.ResolveTransitionTarget != nil {
		target, window, err = a.config.ResolveTransitionTarget(sess, t.Target)
	} else if chain, ok := a.llmClient.(*fallback.Client); ok && t.Cause == "fallback" {
		if node, exists := chain.NodeAt(t.FallbackIndex); exists && node.Name == t.Target.Provider && node.Model == t.Target.Model {
			target = node.Client
		}
	}
	if target == nil && err == nil {
		err = errors.New("target resolver unavailable")
	}
	if err != nil {
		return a.pauseTransition(sess, t, err, onEvent)
	}
	if t.ContextStrategy == "compact" && (t.Target.Provider == "cursor" || t.Target.Provider == "kimi_cli") {
		return a.pauseTransition(sess, t, errors.New("target CLI cannot guarantee tool-free summarization; use switch_auto or a tool-free target"), onEvent)
	}
	t.Compaction.TargetWindow = window
	if t.Phase != "ready" {
		if t.ContextStrategy == "compact" {
			t.Phase = "compacting"
			startedAt := time.Now().UTC()
			t.Compaction.StartedAt = &startedAt
			if err := a.saveTransition(sess, t, onEvent); err != nil {
				return err
			}
		}
		candidate := cloneTransitionSession(sess)
		if t.ContextStrategy == "compact" {
			summary, usage, before, err := a.summarizeTransition(ctx, sess, target, t.Target.Model, window, &t.Compaction)
			if t.Compaction.StartedAt != nil {
				t.Compaction.DurationMs = time.Since(*t.Compaction.StartedAt).Milliseconds()
			}
			t.Compaction.Summarizer = &t.Target
			t.Compaction.Usage = &usage
			t.Compaction.BeforeEstimate = before
			if err != nil {
				t.Compaction.Outcome = "failed"
				if ctx.Err() == nil && fallback.IsSpentPlanError(err.Error()) {
					if onEvent != nil {
						onEvent(Event{Type: EventProviderTrace, Provider: &ProviderTraceEvent{
							Provider: t.Target.Provider, Model: t.Target.Model, Attempt: 1, MaxAttempts: 1,
							Phase: "attempt_failed", Reason: err.Error(),
						}})
					}
					if next := a.nextNodeAfterSummaryLimit(t, err); next != nil {
						session.PutProviderTransition(sess, t)
						if err := a.requestFallbackTransition(sess, next, onEvent); err != nil {
							return err
						}
						return a.transitionBoundary(ctx, sess, onEvent)
					}
				}
				return a.pauseTransition(sess, t, err, onEvent)
			}
			a.activateTransitionSummary(candidate, summary, t.ID)
			// The summary is produced by the concrete target, never the source.
			msg := &candidate.Messages[len(sess.Messages)]
			msg.Provenance = llm.NewProvenance(t.Target.Provider, t.Target.Model)
			msg.Metadata["llm_provenance"] = map[string]interface{}{"provider": t.Target.Provider, "model": t.Target.Model}
			msg.Metadata[messageMetadataLLMUsage] = llmUsageMetadata(usage)
			a.addTokenUsageMetadata(candidate, usage)
			t.Compaction.Outcome = "succeeded"
		}
		startTransitionContext(candidate, t)
		// Estimate the rebuilt request, not the old provider's reported token count.
		preview := *a
		preview.config.Model = t.Target.Model
		preview.config.UsePreviousResponse = false
		preview.config.UseProviderSession = false
		request := preview.buildRequest(ctx, candidate)
		t.Compaction.AfterEstimate = transitionRequestEstimate(request)
		if window > 0 && t.Compaction.AfterEstimate+1024 > window {
			return a.pauseTransition(sess, t, errors.New("rebuilt context exceeds target window; history preserved"), onEvent)
		}
		if err := ctx.Err(); err != nil {
			return a.pauseTransition(sess, t, err, onEvent)
		}
		if t.Mode == "linked_session" {
			return a.linkTransition(sess, candidate, t, onEvent)
		}
		if t.Cause == "fallback" {
			candidate.Metadata["fallback_active_provider"] = t.Target.Provider
			candidate.Metadata["fallback_active_model"] = t.Target.Model
			progress, _ := candidate.Metadata["fallback_progress"].(map[string]interface{})
			if progress == nil {
				progress = map[string]interface{}{}
			}
			progress[t.ChainProvider] = t.FallbackIndex
			candidate.Metadata["fallback_progress"] = progress
		} else {
			selectManualTarget(candidate, t)
		}
		candidate.Metadata["context_window"] = window
		t.Phase = "ready"
		t.TargetOutcome = "selected"
		if err := a.saveTransition(candidate, t, onEvent); err != nil {
			return a.pauseTransition(sess, t, err, onEvent)
		}
		*sess = *candidate
	}
	if chain, ok := a.llmClient.(*fallback.Client); ok && t.Cause == "fallback" {
		chain.CommitTransition(t.FallbackIndex)
	} else {
		a.llmClient = target
	}
	a.config.Provider = t.Target.Provider
	a.config.Model = t.Target.Model
	a.config.ContextWindow = window
	a.config.UsePreviousResponse = false
	a.config.UseProviderSession = false
	a.config.ReasoningEffort = ""
	if t.Cause == "manual" {
		a.config.ReasoningEffort, _ = sess.Metadata["reasoning_effort"].(string)
		if a.config.ReasoningEffort == "" && a.config.DefaultReasoningEffort != nil {
			a.config.ReasoningEffort = a.config.DefaultReasoningEffort(t.Target.Provider)
		}
	}
	t.Phase = "continuing"
	if err := a.saveTransition(sess, t, onEvent); err != nil {
		return err
	}
	a.activeTransitionID = t.ID
	return nil
}
func (a *Agent) completeTransition(sess *session.Session, onEvent func(Event)) error {
	return a.finishTransition(sess, "succeeded", onEvent)
}

// finishTransition closes a continuing transition with the given target outcome,
// so step-limit finalization does not leave a stale "continuing" state behind.
func (a *Agent) finishTransition(sess *session.Session, outcome string, onEvent func(Event)) error {
	t := session.CurrentProviderTransition(sess)
	if t == nil || t.Phase != "continuing" {
		return nil
	}
	t.Phase = "completed"
	t.TargetOutcome = outcome
	return a.saveTransition(sess, t, onEvent)
}

// WHY: CLI providers run the whole tool loop inside one LLM call, so a transition
// stays "continuing" for the entire run. Recording the first visible output lets
// clients stop showing "awaiting response" while the target is already working.
// No Save here: a full-row write mid-call would clobber notes and questions that
// were written to the DB out of band; the next regular save persists the value.
func (a *Agent) markTransitionResponding(sess *session.Session, onEvent func(Event)) {
	t := session.CurrentProviderTransition(sess)
	if t == nil || t.Phase != "continuing" || t.TargetOutcome == "responding" {
		return
	}
	t.TargetOutcome = "responding"
	session.PutProviderTransition(sess, t)
	if onEvent != nil {
		onEvent(Event{Type: EventProviderTransition, Transition: session.CurrentProviderTransition(sess)})
	}
}

// ApplyManualTransition commits a manual switch without a run, for a session whose
// next run is started by something else. History is carried over verbatim.
func ApplyManualTransition(sess *session.Session, t *session.ProviderTransition, window int) {
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	startTransitionContext(sess, t)
	selectManualTarget(sess, t)
	sess.Metadata["context_window"] = window
	t.Compaction.TargetWindow = window
	t.Phase = "completed"
	t.TargetOutcome = "selected"
	session.PutProviderTransition(sess, t)
}
func startTransitionContext(sess *session.Session, t *session.ProviderTransition) {
	invalidateTransitionState(sess)
	sess.Metadata["provider_context_epoch"] = uuid.NewSHA1(uuid.NameSpaceOID, []byte(sess.ID+":"+t.ID)).String()
}
func selectManualTarget(sess *session.Session, t *session.ProviderTransition) {
	sess.Metadata["provider"] = t.Target.Provider
	sess.Metadata["model"] = t.Target.Model
	if t.TargetEffort != nil {
		session.SetReasoningEffort(sess, *t.TargetEffort)
	}
}
func invalidateTransitionState(sess *session.Session) {
	for _, key := range []string{"last_response_id", "provider_session_cursor", "provider_session_identity", "last_llm_request_at", "last_llm_provider", "last_llm_model", "prompt_cache_key", "routed_provider", "routed_model", "fallback_active_provider", "fallback_active_model"} {
		sess.Metadata[key] = ""
	}
	sess.Metadata["current_context_tokens"] = 0
}
func (a *Agent) activateTransitionSummary(sess *session.Session, summary, id string) {
	// Keep every original message in order. Pending user prompts are copied to the
	// active context with new IDs; their originals remain in the archived prefix.
	end := len(sess.Messages)
	start := end
	for start > 0 && sess.Messages[start-1].Role == "user" {
		start--
	}
	pending := append([]session.Message(nil), sess.Messages[start:]...)
	// The text summary cannot carry pixels: re-attach the latest earlier user
	// images so a vision-capable target still sees the original picture.
	var earlier []session.ImageAttachment
	for i := start - 1; i >= 0 && len(earlier) == 0; i-- {
		if sess.Messages[i].Role == "user" {
			earlier = append(earlier, sess.Messages[i].Images...)
		}
	}
	sess.AddAssistantMessageWithMetadata(summary, nil, map[string]interface{}{messageMetadataCompaction: true, "provider_transition_id": id})
	if len(earlier) > 0 {
		sess.AddUserMessageWithImages(session.TransitionEarlierImagesMessage, earlier)
	}
	for _, msg := range pending {
		msg.ID = ""
		// Fresh timestamp keeps the copy after the summary when history is reloaded in time order.
		msg.Timestamp = time.Time{}
		sess.AddMessage(msg)
	}
	if len(pending) == 0 {
		sess.AddUserMessage(transitionContinuationPrompt)
	}
}
func (a *Agent) linkTransition(source, candidate *session.Session, t *session.ProviderTransition, onEvent func(Event)) error {
	// Deterministic ID makes a crash between child-save and source-save recoverable.
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(source.ID+":"+t.ID)).String()
	linked, err := a.sessionManager.Get(id)
	if err != nil {
		linked = session.NewWithStatus(source.AgentID, session.StatusQueued)
		linked.ID = id
		linked.ProjectID = source.ProjectID
		linked.Title = source.Title
		linked.Metadata = map[string]interface{}{"provider": t.Target.Provider, "model": t.Target.Model, "link_type": "continuation", "continuation_source_id": source.ID, "provider_transition_id": t.ID}
		effort, _ := source.Metadata["reasoning_effort"].(string)
		if t.TargetEffort != nil {
			effort = *t.TargetEffort
		}
		session.SetReasoningEffort(linked, effort)
		if value, ok := source.Metadata["work_dir"]; ok {
			linked.Metadata["work_dir"] = value
		}
		linked.SetHookChain(source.HookChain())
		if root, ok := source.Metadata[session.HookRootKey]; ok {
			linked.Metadata[session.HookRootKey] = root
		}
		linked.Messages = a.getActiveConversationMessages(candidate)
		for i := range linked.Messages {
			linked.Messages[i].ID = uuid.NewString()
		}
		if err := a.sessionManager.SaveWithSystemPromptSnapshotFrom(linked, source.ID); err != nil {
			return a.pauseTransition(source, t, err, onEvent)
		}
	}
	t.LinkedSessionID = id
	t.Phase = "linked"
	source.SetStatus(session.StatusPaused)
	if err := a.saveTransition(source, t, onEvent); err != nil {
		return err
	}
	return fmt.Errorf("%w: linked continuation %s is queued", ErrTransitionPaused, id)
}

// Conservative byte estimates deliberately overestimate text. Images are charged
// separately; this is admission safety, not billing or a provider tokenizer.
func transitionRequestEstimate(req *llm.ChatRequest) int {
	raw, _ := json.Marshal(req.Messages)
	defs, _ := json.Marshal(req.Tools)
	return len(raw) + len(defs) + len(req.SystemPrompt) + 128
}

// summarizeTransition records Jev history filtering into stats; before stays the
// unfiltered history size so the notice reflects the real reduction.
func (a *Agent) summarizeTransition(ctx context.Context, sess *session.Session, client llm.Client, model string, window int, stats *session.TransitionCompaction) (string, llm.TokenUsage, int, error) {
	messages := a.getActiveConversationMessages(sess)
	for len(messages) > 0 && messages[len(messages)-1].Role == "user" {
		messages = messages[:len(messages)-1]
	}
	raw, err := json.Marshal(messages)
	usage := llm.TokenUsage{}
	if err != nil {
		return "", usage, 0, err
	}
	before := len(raw)
	// A retry after a pause must not show the previous attempt's Jev result.
	stats.JevUsed, stats.JevScored, stats.JevDropped, stats.JevDroppedBytes = false, 0, 0, 0
	if len(messages) == 0 {
		return "No prior completed work. Follow the pending user prompt.", usage, before, nil
	}
	// The pending user prompt is still in sess, so it anchors the relevance task.
	if filtered, jevStats := filterHistoryWithJev(ctx, a.config.RelevanceGate, compactionRelevanceTask(sess), messages); jevStats.Used {
		stats.JevUsed, stats.JevScored, stats.JevDropped, stats.JevDroppedBytes = true, jevStats.Scored, jevStats.Dropped, jevStats.DroppedBytes
		messages = filtered
	}
	raw, err = transitionSummaryHistory(messages)
	if err != nil {
		return "", usage, before, err
	}
	if window <= 0 {
		window = 8192
	}
	budget := window - len(defaultCompactionPrompt) - 1536
	if budget < 256 {
		return "", usage, before, errors.New("target context window too small for summarization")
	}
	text := string(raw)
	// Bound target cost by request count, not archived bytes (which may include
	// many megabytes of pixels).
	const maxSummaryRequests = 128
	requests := 0
	// Bounded map/reduce uses the target directly, never the failing source or a
	// fallback wrapper. No tools, cursors or session ID can leak into summary calls.
	for round := 0; round < 8; round++ {
		// Check actual encoded chunks before any egress in this round. Leave
		// room for reduction rather than spending the entire cap on the map.
		limit := maxSummaryRequests - requests
		if round == 0 {
			limit -= 7
		}
		chunks := 0
		for remaining := text; len(remaining) > 0; {
			if err := ctx.Err(); err != nil {
				return "", usage, before, err
			}
			chunks++
			if chunks > limit {
				return "", usage, before, fmt.Errorf("history cannot fit within %d summary requests at the target context window; choose a model with a larger context window or compact with the current model before switching", maxSummaryRequests)
			}
			remaining = remaining[transitionSummaryChunkSize(remaining, budget):]
		}
		var summaries []string
		for len(text) > 0 {
			size := transitionSummaryChunkSize(text, budget)
			chunk := text[:size]
			text = text[size:]
			if err := ctx.Err(); err != nil {
				return "", usage, before, err
			}
			if requests >= maxSummaryRequests {
				return "", usage, before, fmt.Errorf("summary reduction reached the limit of %d summary requests; choose a model with a larger context window", maxSummaryRequests)
			}
			requests++
			request := &llm.ChatRequest{Model: model, SystemPrompt: defaultCompactionPrompt, Messages: []llm.Message{{Role: "user", Content: chunk}}, MaxTokens: 1024, Temperature: 0.2}
			var response *llm.ChatResponse
			var err error
			if stream, ok := client.(llm.StreamingClient); ok {
				response, err = stream.ChatStream(summaryContext{ctx}, request, func(llm.StreamEvent) error { return nil })
			} else {
				response, err = client.Chat(summaryContext{ctx}, request)
			}
			if err != nil {
				return "", usage, before, err
			}
			if response == nil {
				return "", usage, before, errors.New("nil compaction response")
			}
			usage.InputTokens += response.Usage.InputTokens
			usage.OutputTokens += response.Usage.OutputTokens
			usage.CachedInputTokens += response.Usage.CachedInputTokens
			usage.ReasoningTokens += response.Usage.ReasoningTokens
			if err := ctx.Err(); err != nil {
				return "", usage, before, err
			}
			summary := strings.TrimSpace(response.Content)
			if summary == "" || len(response.ToolCalls) > 0 {
				return "", usage, before, errors.New("empty or tool-producing compaction response")
			}
			summaries = append(summaries, summary)
		}
		text = strings.Join(summaries, "\n")
		if len(summaries) == 1 && len(text) <= budget {
			return text, usage, before, nil
		}
	}
	return "", usage, before, errors.New("summary reduction exceeded safe limit")
}

// Preserve cancellation/deadlines but hide session/tool-bridge values. Some CLI
// clients derive MCP access from context rather than the request's tool list.
type summaryContext struct{ context.Context }

func (summaryContext) Value(any) any { return nil }
