package config

import (
	"fmt"
	"strings"
)

const (
	TaskEffortAny    = "any"
	TaskEffortLow    = "low"
	TaskEffortMedium = "medium"
	TaskEffortHigh   = "high"
)

// NormalizeSessionTaskEffort accepts low/medium/high; empty means the session has no effort.
func NormalizeSessionTaskEffort(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch value {
	case "", TaskEffortLow, TaskEffortMedium, TaskEffortHigh:
		return value, nil
	default:
		return "", fmt.Errorf("invalid task_effort %q: expected low, medium or high", raw)
	}
}

// NormalizeRuleTaskEffort maps "any" and empty to "" so stored rules stay backward compatible.
func NormalizeRuleTaskEffort(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == TaskEffortAny {
		return "", nil
	}
	normalized, err := NormalizeSessionTaskEffort(value)
	if err != nil {
		return "", fmt.Errorf("invalid task_effort %q: expected any, low, medium or high", raw)
	}
	return normalized, nil
}

// RouterRuleMatchesTaskEffort reports whether a rule may route a session with the given effort.
func RouterRuleMatchesTaskEffort(rule RouterRule, sessionEffort string) bool {
	ruleEffort, err := NormalizeRuleTaskEffort(rule.TaskEffort)
	if err != nil {
		return false
	}
	if ruleEffort == "" {
		return true
	}
	return ruleEffort == strings.ToLower(strings.TrimSpace(sessionEffort))
}

// FilterRouterRulesByTaskEffort keeps the rules eligible for the session effort, preserving order.
func FilterRouterRulesByTaskEffort(rules []RouterRule, sessionEffort string) []RouterRule {
	filtered := make([]RouterRule, 0, len(rules))
	for _, rule := range rules {
		if RouterRuleMatchesTaskEffort(rule, sessionEffort) {
			filtered = append(filtered, rule)
		}
	}
	return filtered
}
