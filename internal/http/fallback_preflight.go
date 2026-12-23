package http

import (
	"context"
	"maps"
	"sort"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

// Some usage sources (Codex, Cursor, OpenRouter) are HTTP calls. The run start must
// not wait on a slow usage endpoint: the in-request skipper remains the backstop,
// so an unknown result here only means the chain starts where it used to.
const fallbackPreflightTimeout = 5 * time.Second

// fallback_progress only records where a session is, not why it left earlier nodes.
// This key keeps, per chain, the node indexes left because of usage, so the session
// can return to them after the limit resets. Nodes left because of request errors
// are never listed: going back would repeat a failing request on every turn.
const fallbackUsageSkippedMetadataKey = "fallback_usage_skipped"

func (s *Server) preflightFallbackStart(ctx context.Context, providerRef config.ProviderType, sess *session.Session) {
	s.preflightFallbackStartWithProbe(ctx, providerRef, sess, s.newUsageProbe())
}

// preflightFallbackStartWithProbe picks the node a run starts on from current usage.
// WHY: the chain used to discover an exhausted head node only inside the first request. The
// run then failed and a provider transition (including context compaction) ran before the
// session produced any answer. Checking usage first starts the run on a usable node.
// WHAT: first returns to the earliest node that was left because of usage and is usable
// again, then advances past exhausted nodes, and persists fallback_progress; the chain
// client, the context window and the UI then all agree on the node the run starts on.
func (s *Server) preflightFallbackStartWithProbe(ctx context.Context, providerRef config.ProviderType, sess *session.Session, probe *usageProbe) {
	if s == nil || sess == nil || s.config == nil {
		return
	}
	ref := config.NormalizeProviderRef(string(providerRef))
	if !config.IsFallbackAggregateRef(ref) && ref != string(config.ProviderFallback) {
		return
	}
	chain, err := s.fallbackNodesForSession(providerRef, sess)
	if err != nil || len(chain) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fallbackPreflightTimeout)
	defer cancel()

	previous := sessionFallbackStartIndex(sess, providerRef)
	// A chain shortened after this session advanced leaves the index past the end,
	// and the client reports "exhausted" before any skip callback can repair it.
	// Clamp so the session can run on the remaining nodes again.
	if previous >= len(chain) {
		setSessionFallbackStartIndex(sess, providerRef, 0)
		setSessionFallbackUsageSkipped(sess, providerRef, nil)
		s.persistPreflightStart(ctx, sess)
		return
	}

	start := previous
	usageSkipped := sessionFallbackUsageSkipped(sess, providerRef)
	for _, idx := range usageSkipped {
		if idx >= previous || ctx.Err() != nil {
			break
		}
		// Only a usage reading that says "fine" brings the session back. An unknown
		// reading would send the request to a possibly still exhausted provider and
		// pay for another transition.
		if verdict := probe.verdict(ctx, chain[idx].Provider, chain[idx].Model); verdict.known && !verdict.skip {
			logging.Info("Fallback chain preflight: node %d/%d %s/%s has usage again, returning from node %d", idx+1, len(chain), chain[idx].Provider, chain[idx].Model, previous+1)
			start = idx
			break
		}
	}

	advanced := start
	var skipped []usageVerdict
	for advanced < len(chain) {
		// Keep a partial advance: nodes already known to be exhausted stay skipped
		// even if a later usage probe runs out of the preflight budget.
		if ctx.Err() != nil {
			break
		}
		verdict := probe.verdict(ctx, chain[advanced].Provider, chain[advanced].Model)
		if !verdict.skip {
			break
		}
		logging.Warn("Fallback chain preflight: node %d/%d %s/%s unusable: %s", advanced+1, len(chain), chain[advanced].Provider, chain[advanced].Model, verdict.reason)
		skipped = append(skipped, verdict)
		advanced++
	}
	// Every node is exhausted: leave the index alone so the chain reports its own
	// aggregate error instead of hiding that nothing can serve the session.
	if advanced >= len(chain) {
		advanced = start
	}
	if advanced == previous {
		return
	}
	kept := make([]int, 0, len(usageSkipped)+advanced-start)
	for _, idx := range usageSkipped {
		if idx < start {
			kept = append(kept, idx)
		}
	}
	for idx := start; idx < advanced; idx++ {
		kept = append(kept, idx)
	}
	setSessionFallbackUsageSkipped(sess, providerRef, kept)
	setSessionFallbackStartIndex(sess, providerRef, advanced)
	if start != previous {
		s.recordUsageSwitch(ctx, sess, chainNodeEndpoint(chain[previous]), chainNodeEndpoint(chain[start]), usageVerdict{reason: usageAvailableAgainReason})
	}
	for i, verdict := range skipped {
		s.recordUsageSwitch(ctx, sess, chainNodeEndpoint(chain[start+i]), chainNodeEndpoint(chain[start+i+1]), verdict)
	}
	s.persistPreflightStart(ctx, sess)
}

// persistPreflightStart writes the advanced start only for the run that owns the
// session. Persisting writes the whole row, so an auxiliary caller working on a
// detached snapshot (session summary, manual compaction, job prep) would delete
// messages a live run appended after the copy. The chain client reads the index
// from the in-memory session, so those callers still start on the right node.
func (s *Server) persistPreflightStart(ctx context.Context, sess *session.Session) {
	if s.sessionManager == nil || !s.sessionManager.HoldsRunLease(ctx, sess.ID) {
		return
	}
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to persist fallback preflight start: %v", err)
	}
}

func sessionFallbackUsageSkipped(sess *session.Session, providerRef config.ProviderType) []int {
	if sess == nil || sess.Metadata == nil {
		return nil
	}
	byProvider, _ := sess.Metadata[fallbackUsageSkippedMetadataKey].(map[string]interface{})
	raw, _ := byProvider[config.NormalizeProviderRef(string(providerRef))].([]interface{})
	indexes := make([]int, 0, len(raw))
	for _, value := range raw {
		switch idx := value.(type) {
		case int:
			indexes = append(indexes, idx)
		case float64:
			indexes = append(indexes, int(idx))
		}
	}
	sort.Ints(indexes)
	return indexes
}

func setSessionFallbackUsageSkipped(sess *session.Session, providerRef config.ProviderType, indexes []int) {
	key := config.NormalizeProviderRef(string(providerRef))
	if sess == nil || key == "" {
		return
	}
	if sess.Metadata == nil {
		sess.Metadata = map[string]interface{}{}
	}
	current, _ := sess.Metadata[fallbackUsageSkippedMetadataKey].(map[string]interface{})
	if current == nil && len(indexes) == 0 {
		return
	}
	// Session snapshots copy only the top level of Metadata, so writing into the
	// nested map in place would also change the live session.
	byProvider := maps.Clone(current)
	if byProvider == nil {
		byProvider = map[string]interface{}{}
	}
	if len(indexes) == 0 {
		delete(byProvider, key)
	} else {
		// []interface{} is the shape a database read returns, so the in-memory
		// session and a reloaded one are parsed the same way.
		stored := make([]interface{}, 0, len(indexes))
		for _, idx := range indexes {
			stored = append(stored, idx)
		}
		byProvider[key] = stored
	}
	sess.Metadata[fallbackUsageSkippedMetadataKey] = byProvider
}

// recordSessionFallbackUsageSkip reports whether the index was newly recorded.
func recordSessionFallbackUsageSkip(sess *session.Session, providerRef config.ProviderType, idx int) bool {
	if sess == nil || idx < 0 {
		return false
	}
	indexes := sessionFallbackUsageSkipped(sess, providerRef)
	for _, existing := range indexes {
		if existing == idx {
			return false
		}
	}
	setSessionFallbackUsageSkipped(sess, providerRef, append(indexes, idx))
	return true
}
