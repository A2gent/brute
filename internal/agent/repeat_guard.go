package agent

import (
	"crypto/sha256"
	"strings"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
)

const (
	repeatGuardNudgeAt  = 3
	repeatGuardAskAt    = 6
	repeatGuardResult   = "Identical to an earlier call in this run; result unchanged (see above). Use the result you already have, change the arguments, or give the final answer."
	repeatGuardQuestion = "I keep repeating the same tool call without getting new information. Can you provide the missing information, or choose a different approach?"
)

var repeatGuardReadTools = map[string]bool{
	"read":           true,
	"glob":           true,
	"find_files":     true,
	"file_search":    true,
	"grep":           true,
	"content_search": true,
}

type repeatGuard struct {
	results  map[[32]byte][32]byte
	streak   int
	nudged   bool
	lastTool string
}

type repeatGuardPlan struct {
	execute []llm.ToolCall
	origin  []int
	inTurn  []bool
	keys    [][32]byte
	guarded []bool
}

func repeatGuardToolName(name string) string {
	trimmed := strings.TrimSpace(name)
	if idx := strings.LastIndex(trimmed, "."); idx >= 0 && idx+1 < len(trimmed) {
		return strings.TrimSpace(trimmed[idx+1:])
	}
	return trimmed
}

func (g *repeatGuard) plan(calls []llm.ToolCall) repeatGuardPlan {
	plan := repeatGuardPlan{
		execute: make([]llm.ToolCall, 0, len(calls)),
		origin:  make([]int, len(calls)),
		inTurn:  make([]bool, len(calls)),
		keys:    make([][32]byte, len(calls)),
		guarded: make([]bool, len(calls)),
	}
	firstInTurn := map[[32]byte]int{}
	for i, call := range calls {
		name := repeatGuardToolName(call.Name)
		if repeatGuardReadTools[name] {
			plan.guarded[i] = true
			plan.keys[i] = stallCallKey(name, canonicalToolArgs(strings.TrimSpace(call.Input)))
			if first, ok := firstInTurn[plan.keys[i]]; ok {
				plan.origin[i] = plan.origin[first]
				plan.inTurn[i] = true
				continue
			}
			firstInTurn[plan.keys[i]] = i
		}
		plan.origin[i] = len(plan.execute)
		plan.execute = append(plan.execute, call)
	}
	return plan
}

func (g *repeatGuard) apply(calls []llm.ToolCall, plan repeatGuardPlan, executed []llm.ToolResult) []llm.ToolResult {
	if g.results == nil {
		g.results = map[[32]byte][32]byte{}
	}
	results := make([]llm.ToolResult, len(calls))
	progress, duplicates := false, 0
	for i, call := range calls {
		result := executed[plan.origin[i]]
		if !plan.guarded[i] {
			results[i] = result
			progress = progress || !result.IsError
			continue
		}
		duplicate := false
		if plan.inTurn[i] {
			result.ToolCallID = call.ID
			result.DurationMs = 0
			duplicate = !result.IsError
		} else if !result.IsError {
			hash := sha256.Sum256([]byte(result.Content))
			previous, seen := g.results[plan.keys[i]]
			duplicate = seen && previous == hash
			g.results[plan.keys[i]] = hash
		}
		if !duplicate {
			results[i] = result
			progress = progress || !result.IsError
			continue
		}
		duplicates++
		g.lastTool = repeatGuardToolName(call.Name)
		results[i] = llm.ToolResult{
			ToolCallID: call.ID,
			Name:       result.Name,
			Content:    repeatGuardResult,
			Metadata:   map[string]interface{}{"duplicate_tool_call": true},
			DurationMs: result.DurationMs,
		}
	}
	if progress {
		g.streak, g.nudged = 0, false
	} else {
		g.streak += duplicates
	}
	return results
}

func (g *repeatGuard) escalate(sess *session.Session) (string, bool) {
	metadata := map[string]interface{}{"repeat_guard": true, "repeat_guard_streak": g.streak}
	switch {
	case g.nudged && g.streak >= repeatGuardAskAt:
		return askUserToUnblock(sess, repeatGuardQuestion, metadata), true
	case !g.nudged && g.streak >= repeatGuardNudgeAt:
		g.nudged = true
		addStallNudge(sess, g.lastTool, metadata)
		return "", true
	}
	return "", false
}
