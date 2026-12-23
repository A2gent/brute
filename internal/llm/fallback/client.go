package fallback

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/logging"
)

const (
	DefaultMaxRetries   = 3
	DefaultRetryBackoff = 1 * time.Second
)

const nativeToolsFailureReason = "failed after its own tools already ran, so the request was not retried"

// Node represents one provider node in fallback chain order.
type Node struct {
	Name            string
	Model           string
	ReasoningEffort string
	Client          llm.Client
}

// NodeSkipFunc reports whether a chain node should be bypassed before any LLM call.
// The reason is included in logs, traces, and aggregate errors. A zero resetsAt means unknown.
type NodeSkipFunc func(ctx context.Context, node Node) (skip bool, reason string, resetsAt time.Time)

// Client attempts providers in order and falls back on transient/provider-side failures.
// Each provider is retried up to MaxRetries times before moving to the next.
type Client struct {
	nodes       []Node
	maxRetries  int
	nodeSkipper NodeSkipFunc
	mu          sync.Mutex
	current     int // current provider index; only moves forward
}

// ClientOption configures the fallback client.
type ClientOption func(*Client)

// WithMaxRetries sets the maximum number of retries per provider.
func WithMaxRetries(n int) ClientOption {
	return func(c *Client) {
		if n >= 0 {
			c.maxRetries = n
		}
	}
}

// WithStartIndex seeds the fallback chain at a specific node index.
// Useful for session-scoped sticky progression across separate requests.
func WithStartIndex(idx int) ClientOption {
	return func(c *Client) {
		if idx >= 0 {
			c.current = idx
		}
	}
}

// WithNodeSkipper bypasses nodes when the callback returns skip=true.
// Used to skip providers with known-zero usage before attempting a request.
func WithNodeSkipper(skip NodeSkipFunc) ClientOption {
	return func(c *Client) {
		c.nodeSkipper = skip
	}
}

func NewClient(nodes []Node, opts ...ClientOption) *Client {
	copied := make([]Node, 0, len(nodes))
	for _, node := range nodes {
		if node.Client == nil {
			continue
		}
		node.Client = llm.WithProvenance(node.Client, node.Name, node.Model)
		copied = append(copied, node)
	}
	c := &Client{
		nodes:      copied,
		maxRetries: DefaultMaxRetries,
		current:    0,
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.current < 0 {
		c.current = 0
	}
	if c.current > len(c.nodes) {
		c.current = len(c.nodes)
	}
	return c
}

func (c *Client) Chat(ctx context.Context, request *llm.ChatRequest) (*llm.ChatResponse, error) {
	if len(c.nodes) == 0 {
		return nil, fmt.Errorf("fallback chain has no providers")
	}
	start := c.currentIndex()
	if start >= len(c.nodes) {
		return nil, fmt.Errorf("fallback chain exhausted all providers")
	}

	var failures []string
	for i := start; i < len(c.nodes); i++ {
		node := c.nodes[i]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if skip, reason, resetsAt := c.shouldSkipNode(ctx, node); skip {
			if err := c.boundary(ctx, i, reason, "skipped_usage_limit", 0, resetsAt); err != nil {
				return nil, err
			}
			failures = append(failures, formatSkippedFailure(node.Name, reason))
			c.setCurrentIndex(i + 1)
			continue
		}
		nodeReq := cloneRequestForNode(request, node)
		var lastErr error
		attempts := 0
		for attempt := 0; attempt <= c.maxRetries; attempt++ {
			attempts = attempt + 1
			if attempt > 0 {
				logging.Info("Retrying provider %s (attempt %d/%d)", node.Name, attempt+1, c.maxRetries+1)
				if err := sleepWithContext(ctx, retryBackoff(attempt)); err != nil {
					return nil, fmt.Errorf("retry interrupted: %w", err)
				}
			}

			resp, err := node.Client.Chat(ctx, nodeReq)
			if err == nil {
				c.setCurrentIndex(i)
				if i > 0 || attempt > 0 {
					logging.Warn("Fallback chain recovered on provider %s (position %d, attempt %d)", node.Name, i+1, attempt+1)
				}
				return resp, nil
			}

			lastErr = err
			if !isRetryableError(ctx, err) {
				break
			}
			logging.Warn("Provider %s failed (attempt %d/%d): %v", node.Name, attempt+1, c.maxRetries+1, err)
		}

		if boundaryEnabled(ctx) && llm.IsUnsafeForRetry(lastErr) {
			return nil, lastErr
		}
		if !isFallbackableError(ctx, lastErr) {
			return nil, fmt.Errorf("%s failed: %w", node.Name, lastErr)
		}
		if err := c.boundary(ctx, i, lastErr.Error(), "failed", attempts, time.Time{}); err != nil {
			return nil, err
		}
		failures = append(failures, fmt.Sprintf("%s: %v", node.Name, lastErr))
		logging.Warn("Fallback chain provider %s exhausted retries, trying next provider: %v", node.Name, lastErr)
		c.setCurrentIndex(i + 1)
	}

	c.setCurrentIndex(len(c.nodes))
	return nil, fmt.Errorf("all fallback providers failed: %s", strings.Join(failures, " | "))
}

func (c *Client) ChatStream(ctx context.Context, request *llm.ChatRequest, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
	if len(c.nodes) == 0 {
		return nil, fmt.Errorf("fallback chain has no providers")
	}
	start := c.currentIndex()
	if start >= len(c.nodes) {
		return nil, fmt.Errorf("fallback chain exhausted all providers")
	}

	var failures []string
	for i := start; i < len(c.nodes); i++ {
		node := c.nodes[i]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if skip, reason, resetsAt := c.shouldSkipNode(ctx, node); skip {
			nextNode := ""
			nextModel := ""
			if i+1 < len(c.nodes) {
				nextNode = c.nodes[i+1].Name
				nextModel = strings.TrimSpace(c.nodes[i+1].Model)
			}
			emitProviderTrace(onEvent, llm.StreamEvent{
				Type:          llm.StreamEventProviderTrace,
				Provider:      node.Name,
				Model:         strings.TrimSpace(node.Model),
				NodeIndex:     i + 1,
				TotalNodes:    len(c.nodes),
				Phase:         "skipped_usage_limit",
				Reason:        reason,
				FallbackTo:    nextNode,
				FallbackModel: nextModel,
			})
			if err := c.boundary(ctx, i, reason, "skipped_usage_limit", 0, resetsAt); err != nil {
				return nil, err
			}
			failures = append(failures, formatSkippedFailure(node.Name, reason))
			c.setCurrentIndex(i + 1)
			continue
		}
		nodeReq := cloneRequestForNode(request, node)
		emitProviderTrace(onEvent, llm.StreamEvent{
			Type:        llm.StreamEventProviderTrace,
			Provider:    node.Name,
			Model:       strings.TrimSpace(node.Model),
			Attempt:     1,
			MaxAttempts: c.maxRetries + 1,
			NodeIndex:   i + 1,
			TotalNodes:  len(c.nodes),
			Phase:       "provider_selected",
		})

		var lastErr error
		attempts := 0
		for attempt := 0; attempt <= c.maxRetries; attempt++ {
			attempts = attempt + 1
			if attempt > 0 {
				logging.Info("Retrying provider %s (attempt %d/%d)", node.Name, attempt+1, c.maxRetries+1)
				retryReason := ""
				if lastErr != nil {
					retryReason = enrichTraceReason(ctx, lastErr)
				}
				emitProviderTrace(onEvent, llm.StreamEvent{
					Type:        llm.StreamEventProviderTrace,
					Provider:    node.Name,
					Model:       strings.TrimSpace(node.Model),
					Attempt:     attempt + 1,
					MaxAttempts: c.maxRetries + 1,
					NodeIndex:   i + 1,
					TotalNodes:  len(c.nodes),
					Phase:       "retrying",
					Reason:      retryReason,
				})
				if err := sleepWithContext(ctx, retryBackoff(attempt)); err != nil {
					return nil, fmt.Errorf("retry interrupted: %w", err)
				}
			}

			emitted := false
			nativeToolsStarted := false
			var wrappedOnEvent func(llm.StreamEvent) error
			{
				wrappedOnEvent = func(ev llm.StreamEvent) error {
					if ev.Type == llm.StreamEventToolStarted || ev.Type == llm.StreamEventToolCompleted || ev.Type == llm.StreamEventToolOutput {
						nativeToolsStarted = true
					}
					if llm.IsResponseProgressEvent(ev) {
						emitted = true
					}
					if onEvent != nil {
						return onEvent(ev)
					}
					return nil
				}
			}

			streamClient, ok := node.Client.(llm.StreamingClient)
			if !ok {
				resp, err := node.Client.Chat(ctx, nodeReq)
				if err == nil {
					if i > 0 || attempt > 0 {
						logging.Warn("Fallback chain recovered on provider %s (position %d, attempt %d)", node.Name, i+1, attempt+1)
					}
					emitProviderTrace(onEvent, llm.StreamEvent{
						Type:        llm.StreamEventProviderTrace,
						Provider:    node.Name,
						Model:       strings.TrimSpace(node.Model),
						Attempt:     attempt + 1,
						MaxAttempts: c.maxRetries + 1,
						NodeIndex:   i + 1,
						TotalNodes:  len(c.nodes),
						Phase:       "completed",
						Recovered:   i > 0 || attempt > 0,
					})
					c.setCurrentIndex(i)
					return resp, nil
				}
				lastErr = err
				reason := enrichTraceReason(ctx, err)
				if !isRetryableError(ctx, err) {
					emitProviderTrace(onEvent, llm.StreamEvent{
						Type:        llm.StreamEventProviderTrace,
						Provider:    node.Name,
						Model:       strings.TrimSpace(node.Model),
						Attempt:     attempt + 1,
						MaxAttempts: c.maxRetries + 1,
						NodeIndex:   i + 1,
						TotalNodes:  len(c.nodes),
						Phase:       "attempt_failed",
						Reason:      reason,
					})
					break
				}
				logging.Warn("Provider %s failed (attempt %d/%d): %v", node.Name, attempt+1, c.maxRetries+1, err)
				emitProviderTrace(onEvent, llm.StreamEvent{
					Type:        llm.StreamEventProviderTrace,
					Provider:    node.Name,
					Model:       strings.TrimSpace(node.Model),
					Attempt:     attempt + 1,
					MaxAttempts: c.maxRetries + 1,
					NodeIndex:   i + 1,
					TotalNodes:  len(c.nodes),
					Phase:       "attempt_failed",
					Reason:      reason,
				})
				continue
			}

			resp, err := streamClient.ChatStream(ctx, nodeReq, wrappedOnEvent)
			if err == nil {
				if i > 0 || attempt > 0 {
					logging.Warn("Fallback chain recovered on provider %s (position %d, attempt %d)", node.Name, i+1, attempt+1)
				}
				emitProviderTrace(onEvent, llm.StreamEvent{
					Type:        llm.StreamEventProviderTrace,
					Provider:    node.Name,
					Model:       strings.TrimSpace(node.Model),
					Attempt:     attempt + 1,
					MaxAttempts: c.maxRetries + 1,
					NodeIndex:   i + 1,
					TotalNodes:  len(c.nodes),
					Phase:       "completed",
					Recovered:   i > 0 || attempt > 0,
				})
				c.setCurrentIndex(i)
				return resp, nil
			}

			if nativeToolsStarted {
				emitProviderTrace(onEvent, llm.StreamEvent{
					Type:        llm.StreamEventProviderTrace,
					Provider:    node.Name,
					Model:       strings.TrimSpace(node.Model),
					Attempt:     attempt + 1,
					MaxAttempts: c.maxRetries + 1,
					NodeIndex:   i + 1,
					TotalNodes:  len(c.nodes),
					Phase:       "attempt_failed_partial",
					Reason:      nativeToolsFailureReason + ": " + enrichTraceReason(ctx, err),
				})
				return nil, llm.UnsafeForRetry(fmt.Errorf("%s %s: %w", node.Name, nativeToolsFailureReason, err))
			}
			lastErr = err
			reason := enrichTraceReason(ctx, err)
			if emitted {
				if isRetryableError(ctx, err) {
					logging.Warn("Provider %s failed after partial stream (attempt %d/%d): %v", node.Name, attempt+1, c.maxRetries+1, err)
					emitProviderTrace(onEvent, llm.StreamEvent{
						Type:        llm.StreamEventProviderTrace,
						Provider:    node.Name,
						Model:       strings.TrimSpace(node.Model),
						Attempt:     attempt + 1,
						MaxAttempts: c.maxRetries + 1,
						NodeIndex:   i + 1,
						TotalNodes:  len(c.nodes),
						Phase:       "attempt_failed_partial",
						Reason:      reason,
					})
					continue
				}
				emitProviderTrace(onEvent, llm.StreamEvent{
					Type:        llm.StreamEventProviderTrace,
					Provider:    node.Name,
					Model:       strings.TrimSpace(node.Model),
					Attempt:     attempt + 1,
					MaxAttempts: c.maxRetries + 1,
					NodeIndex:   i + 1,
					TotalNodes:  len(c.nodes),
					Phase:       "attempt_failed_partial",
					Reason:      reason,
				})
				break
			}
			if !isRetryableError(ctx, err) {
				emitProviderTrace(onEvent, llm.StreamEvent{
					Type:        llm.StreamEventProviderTrace,
					Provider:    node.Name,
					Model:       strings.TrimSpace(node.Model),
					Attempt:     attempt + 1,
					MaxAttempts: c.maxRetries + 1,
					NodeIndex:   i + 1,
					TotalNodes:  len(c.nodes),
					Phase:       "attempt_failed",
					Reason:      reason,
				})
				break
			}
			logging.Warn("Provider %s failed (attempt %d/%d): %v", node.Name, attempt+1, c.maxRetries+1, err)
			emitProviderTrace(onEvent, llm.StreamEvent{
				Type:        llm.StreamEventProviderTrace,
				Provider:    node.Name,
				Model:       strings.TrimSpace(node.Model),
				Attempt:     attempt + 1,
				MaxAttempts: c.maxRetries + 1,
				NodeIndex:   i + 1,
				TotalNodes:  len(c.nodes),
				Phase:       "attempt_failed",
				Reason:      reason,
			})
		}

		if boundaryEnabled(ctx) && llm.IsUnsafeForRetry(lastErr) {
			return nil, lastErr
		}
		if !isFallbackableError(ctx, lastErr) {
			return nil, fmt.Errorf("%s failed: %w", node.Name, lastErr)
		}
		if err := c.boundary(ctx, i, lastErr.Error(), "failed", attempts, time.Time{}); err != nil {
			return nil, err
		}
		failures = append(failures, fmt.Sprintf("%s: %v", node.Name, lastErr))
		logging.Warn("Fallback chain provider %s exhausted retries, trying next provider: %v", node.Name, lastErr)
		nextNode := ""
		nextModel := ""
		if i+1 < len(c.nodes) {
			nextNode = c.nodes[i+1].Name
			nextModel = strings.TrimSpace(c.nodes[i+1].Model)
		}
		emitProviderTrace(onEvent, llm.StreamEvent{
			Type:          llm.StreamEventProviderTrace,
			Provider:      node.Name,
			Model:         strings.TrimSpace(node.Model),
			Attempt:       attempts,
			MaxAttempts:   c.maxRetries + 1,
			NodeIndex:     i + 1,
			TotalNodes:    len(c.nodes),
			Phase:         "switching_provider",
			Reason:        enrichTraceReason(ctx, lastErr),
			FallbackTo:    nextNode,
			FallbackModel: nextModel,
		})
		c.setCurrentIndex(i + 1)
	}

	c.setCurrentIndex(len(c.nodes))
	return nil, fmt.Errorf("all fallback providers failed: %s", strings.Join(failures, " | "))
}

func (c *Client) currentIndex() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *Client) setCurrentIndex(idx int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx > c.current {
		c.current = idx
	}
}

func (c *Client) shouldSkipNode(ctx context.Context, node Node) (bool, string, time.Time) {
	if c.nodeSkipper == nil {
		return false, "", time.Time{}
	}
	skip, reason, resetsAt := c.nodeSkipper(ctx, node)
	if !skip {
		return false, "", time.Time{}
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "usage limit reached"
	}
	logging.Warn("Fallback chain skipping provider %s/%s: %s", node.Name, strings.TrimSpace(node.Model), reason)
	return true, reason, resetsAt
}

func formatSkippedFailure(provider, reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Sprintf("%s: skipped (usage limit reached)", provider)
	}
	return fmt.Sprintf("%s: skipped (%s)", provider, reason)
}

func emitProviderTrace(onEvent func(llm.StreamEvent) error, ev llm.StreamEvent) {
	if onEvent == nil {
		return
	}
	if err := onEvent(ev); err != nil {
		logging.Debug("provider trace event dropped: %v", err)
	}
}

func enrichTraceReason(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	reason := strings.TrimSpace(err.Error())
	if reason == "" {
		return ""
	}
	if !strings.Contains(strings.ToLower(reason), "deadline") && !strings.Contains(strings.ToLower(reason), "timeout") {
		return reason
	}
	if deadline, ok := ctx.Deadline(); ok {
		budget := time.Until(deadline)
		if budget < 0 {
			budget = 0
		}
		return fmt.Sprintf("%s (request deadline=%s, remaining budget=%s)", reason, deadline.Format(time.RFC3339), budget.Round(time.Second))
	}
	return reason + " (request deadline=none)"
}

func cloneRequestForNode(request *llm.ChatRequest, node Node) *llm.ChatRequest {
	if request == nil {
		request = &llm.ChatRequest{}
	}
	copied := *request
	copied.Model = strings.TrimSpace(node.Model)
	if effort := strings.TrimSpace(node.ReasoningEffort); effort != "" {
		copied.ReasoningEffort = effort
	}
	return &copied
}

// retryBackoff returns the backoff duration for the given attempt (exponential with jitter).
func retryBackoff(attempt int) time.Duration {
	base := DefaultRetryBackoff
	for i := 0; i < attempt; i++ {
		base *= 2
	}
	if base > 30*time.Second {
		base = 30 * time.Second
	}
	return base
}

// sleepWithContext sleeps for the specified duration or returns early if context is cancelled.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// isRetryableError determines if an error is worth retrying within the same provider.
// This is more permissive than isFallbackableError - includes transient network issues.
func isRetryableError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if llm.IsUnsafeForRetry(err) || llm.IsNonRetryable(err) {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}

	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" || IsSpentPlanError(msg) {
		return false
	}

	// Network and connection errors - worth retrying
	if strings.Contains(msg, "context canceled") || strings.Contains(msg, "context cancelled") {
		// Local cancellation is already handled via ctx.Err() above. When context
		// is still active, this usually indicates a transient upstream failure.
		return true
	}
	if strings.Contains(msg, "context deadline exceeded") {
		return true // Timeout - retry
	}
	if strings.Contains(msg, "failed to connect") || strings.Contains(msg, "request failed") ||
		strings.Contains(msg, "connection refused") || strings.Contains(msg, "dial tcp") ||
		strings.Contains(msg, "no such host") || strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "temporarily unavailable") || strings.Contains(msg, "tls handshake") ||
		strings.Contains(msg, "eof") || strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") {
		return true
	}

	// Rate limits - retry with backoff
	if isRateLimitMessage(msg) {
		return true
	}

	// Server errors (5xx) - retry
	if hasStatusCodeInRange(msg, 500, 599) {
		return true
	}

	// Overloaded errors
	if strings.Contains(msg, "overloaded") || strings.Contains(msg, "503") || strings.Contains(msg, "502") {
		return true
	}

	return false
}

// isFallbackableError determines if we should try the next provider in the chain.
// Auth errors should fallback to next provider, but context cancellation should not.
func isFallbackableError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}

	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	// Authentication fails before a provider can execute the request, so trying a
	// different provider is safe even when the original client forbids same-node retries.
	if isAuthenticationError(msg) {
		return true
	}
	if llm.IsUnsafeForRetry(err) {
		return false
	}

	// All retryable errors are also fallbackable
	if isRetryableError(ctx, err) {
		return true
	}

	// Billing errors - fallback to next provider
	if strings.Contains(msg, "invalid api key") || isQuotaMessage(msg) || strings.Contains(msg, "403") {
		return true
	}

	return false
}

func isAuthenticationError(msg string) bool {
	return strings.Contains(msg, "unauthorized") || strings.Contains(msg, "authentication") ||
		strings.Contains(msg, "authenticate") || strings.Contains(msg, "not logged in") ||
		strings.Contains(msg, "login required") || strings.Contains(msg, "oauth") ||
		strings.Contains(msg, "invalid api key") || strings.Contains(msg, "401")
}

func hasStatusCodeInRange(message string, min int, max int) bool {
	start := strings.Index(message, "(")
	for start >= 0 {
		end := strings.Index(message[start:], ")")
		if end < 0 {
			return false
		}
		codeText := strings.TrimSpace(message[start+1 : start+end])
		if code, err := strconv.Atoi(codeText); err == nil && code >= min && code <= max {
			return true
		}
		next := start + end + 1
		rest := message[next:]
		offset := strings.Index(rest, "(")
		if offset < 0 {
			return false
		}
		start = next + offset
	}
	return false
}
