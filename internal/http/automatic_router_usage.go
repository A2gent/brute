package http

import (
	"context"
	"fmt"
	"strings"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

// chooseRoutingRule picks the rule for a run and leaves out rules whose target is out
// of usage. WHY: the router used to send a session to a provider that could not answer
// (limit reached or below its weekly reserve), and the run failed on the first request.
// A sticky route is kept while its target is usable; once it is not, the session is
// routed again among the usable rules and that route becomes the sticky one.
// With no usable rule the old behaviour stays, so the provider reports its own error.
func (s *Server) chooseRoutingRule(ctx context.Context, userPrompt string, autoCfg config.Provider, rules []config.RouterRule, sess *session.Session, probe *usageProbe) (*config.RouterRule, string, error) {
	sticky, stickyReason := stickyRoutingRule(sess, rules)
	if len(rules) < 2 || autoCfg.RouterIgnoreUsage {
		if sticky != nil {
			return sticky, stickyReason, nil
		}
		return s.selectRoutingRule(ctx, userPrompt, autoCfg, rules)
	}

	probeCtx, cancel := context.WithTimeout(ctx, fallbackPreflightTimeout)
	defer cancel()
	if sticky != nil {
		if skip, _ := s.routingRuleUsageSkip(probeCtx, probe, *sticky, sess); !skip {
			return sticky, stickyReason, nil
		}
	}

	usable := make([]config.RouterRule, 0, len(rules))
	var skipped []string
	for _, rule := range rules {
		skip, why := s.routingRuleUsageSkip(probeCtx, probe, rule, sess)
		if !skip {
			usable = append(usable, rule)
			continue
		}
		logging.Warn("Automatic router: rule %q -> %s is out of usage: %s", rule.Match, rule.Provider, why)
		skipped = append(skipped, fmt.Sprintf("%q -> %s (%s)", rule.Match, rule.Provider, why))
	}
	if len(usable) == 0 {
		logging.Warn("Automatic router: every rule target is out of usage, routing among all rules")
		if sticky != nil {
			return sticky, stickyReason, nil
		}
		return s.selectRoutingRule(ctx, userPrompt, autoCfg, rules)
	}
	if len(skipped) == 0 {
		return s.selectRoutingRule(ctx, userPrompt, autoCfg, rules)
	}

	note := "skipped out-of-usage rules: " + strings.Join(skipped, ", ")
	// Runs resumed without a new user message (an answered question, a callback)
	// have nothing to classify; they used to rely on the sticky route.
	if sticky != nil && userPrompt == "" {
		return &usable[0], "first usable rule; " + note, nil
	}
	chosen, reason, err := s.selectRoutingRule(ctx, userPrompt, autoCfg, usable)
	if err != nil {
		return nil, "", err
	}
	return chosen, strings.TrimSpace(reason) + "; " + note, nil
}

// routingRuleUsageSkip reports whether a rule's target cannot serve a request now.
// A chain target is out of usage only when none of its nodes can serve.
func (s *Server) routingRuleUsageSkip(ctx context.Context, probe *usageProbe, rule config.RouterRule, sess *session.Session) (bool, string) {
	ref := config.NormalizeProviderRef(rule.Provider)
	if !config.IsFallbackAggregateRef(ref) && ref != string(config.ProviderFallback) {
		verdict := probe.verdict(ctx, ref, rule.Model)
		return verdict.skip, verdict.reason
	}
	chain, err := s.fallbackNodesForSession(config.ProviderType(ref), sess)
	if err != nil || len(chain) == 0 {
		return false, ""
	}
	reasons := make([]string, 0, len(chain))
	for _, node := range chain {
		verdict := probe.verdict(ctx, node.Provider, node.Model)
		if !verdict.skip {
			return false, ""
		}
		reasons = append(reasons, node.Provider+"/"+node.Model+": "+verdict.reason)
	}
	return true, "every chain node is out of usage: " + strings.Join(reasons, " | ")
}

// clearStateOfPreviousRoute drops the continuation handle of the provider a session
// was routed to before. A route changed between turns does not go through a provider
// transition, and a response ID is only valid for the provider that issued it.
func clearStateOfPreviousRoute(sess *session.Session, target config.ProviderType) {
	previous, _ := sessionRoutedProviderAndModel(sess)
	if previous == "" || config.NormalizeProviderRef(previous) == config.NormalizeProviderRef(string(target)) {
		return
	}
	delete(sess.Metadata, "last_response_id")
}
