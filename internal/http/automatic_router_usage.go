package http

import (
	"context"
	"fmt"
	"strings"
	"time"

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
	var stickyVerdict usageVerdict
	if sticky != nil {
		if stickyVerdict = s.routingRuleUsageVerdict(probeCtx, probe, *sticky, sess); !stickyVerdict.skip {
			return sticky, stickyReason, nil
		}
	}

	usable := make([]config.RouterRule, 0, len(rules))
	var skipped []string
	for _, rule := range rules {
		verdict := s.routingRuleUsageVerdict(probeCtx, probe, rule, sess)
		if !verdict.skip {
			usable = append(usable, rule)
			continue
		}
		logging.Warn("Automatic router: rule %q -> %s is out of usage: %s", rule.Match, rule.Provider, verdict.reason)
		skipped = append(skipped, fmt.Sprintf("%q -> %s (%s)", rule.Match, rule.Provider, verdict.reason))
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
		s.recordUsageSwitch(ctx, sess, s.routingRuleEndpoint(*sticky, sess), s.routingRuleEndpoint(usable[0], sess), stickyVerdict)
		return &usable[0], "first usable rule; " + note, nil
	}
	chosen, reason, err := s.selectRoutingRule(ctx, userPrompt, autoCfg, usable)
	if err != nil {
		return nil, "", err
	}
	if sticky != nil {
		s.recordUsageSwitch(ctx, sess, s.routingRuleEndpoint(*sticky, sess), s.routingRuleEndpoint(*chosen, sess), stickyVerdict)
	}
	return chosen, strings.TrimSpace(reason) + "; " + note, nil
}

// routingRuleEndpoint names the model a rule runs on, resolving a chain to its current node.
func (s *Server) routingRuleEndpoint(rule config.RouterRule, sess *session.Session) session.ProviderEndpoint {
	ref := config.ProviderType(config.NormalizeProviderRef(rule.Provider))
	if config.IsFallbackAggregateRef(string(ref)) || ref == config.ProviderFallback {
		if chain, err := s.fallbackNodesForSession(ref, sess); err == nil && len(chain) > 0 {
			return chainNodeEndpoint(chain[min(sessionFallbackStartIndex(sess, ref), len(chain)-1)])
		}
	}
	model := strings.TrimSpace(rule.Model)
	if model == "" {
		model = s.resolveModelForProvider(ref)
	}
	return session.ProviderEndpoint{Provider: string(ref), Model: model}
}

// routingRuleUsageVerdict reports whether a rule's target cannot serve a request now.
// A chain target is out of usage only when none of its nodes can serve.
func (s *Server) routingRuleUsageVerdict(ctx context.Context, probe *usageProbe, rule config.RouterRule, sess *session.Session) usageVerdict {
	ref := config.NormalizeProviderRef(rule.Provider)
	if !config.IsFallbackAggregateRef(ref) && ref != string(config.ProviderFallback) {
		return probe.verdict(ctx, ref, rule.Model)
	}
	chain, err := s.fallbackNodesForSession(config.ProviderType(ref), sess)
	if err != nil || len(chain) == 0 {
		return usageVerdict{}
	}
	reasons := make([]string, 0, len(chain))
	var until time.Time
	for _, node := range chain {
		verdict := probe.verdict(ctx, node.Provider, node.Model)
		if !verdict.skip {
			return usageVerdict{}
		}
		if until.IsZero() || (!verdict.until.IsZero() && verdict.until.Before(until)) {
			until = verdict.until
		}
		reasons = append(reasons, node.Provider+"/"+node.Model+": "+verdict.reason)
	}
	return usageVerdict{skip: true, reason: "every chain node is out of usage: " + strings.Join(reasons, " | "), until: until}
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
