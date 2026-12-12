package config

import (
	"fmt"
	"strings"
)

const (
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

// ChainForTaskEffort returns the effort-specific chain when one is configured, else the default chain.
func (a FallbackAggregate) ChainForTaskEffort(effort string) []FallbackChainNode {
	if chain := a.EffortChains[strings.ToLower(strings.TrimSpace(effort))]; len(chain) > 0 {
		return chain
	}
	return a.Chain
}
