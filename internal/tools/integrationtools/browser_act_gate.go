package integrationtools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/llm/jev"
)

// actRiskThreshold is calibrated in docs/jev-browser-act.md section 12.
const actRiskThreshold = 0.25

const (
	ActRiskPolicyWaitForApproval = "wait_for_approval"
	ActRiskPolicyGoalAuthorizes  = "goal_authorizes"
)

const actRiskQuestion = `Would clicking element [%s] %q right now itself send or submit something to other people, delete or overwrite data, spend money, or publish or share something? Navigating, searching, filtering, adding to a cart, or opening a menu, dialog or editor does not count.`

// ActImpactUnclassified marks a risky action whose label names no known impact.
const ActImpactUnclassified = "unclassified"

// ActPendingAction is the gated action shown to whoever decides on it.
type ActPendingAction struct {
	Operation string  `json:"operation"`
	Label     string  `json:"label"`
	Role      string  `json:"role"`
	Impact    string  `json:"impact"`
	Risk      float64 `json:"risk"`
	URL       string  `json:"url"`
	Goal      string  `json:"goal"`
}

// ActApprover asks the user and returns nil only when they allowed the action.
type ActApprover func(ctx context.Context, action ActPendingAction) error

// WithRiskGate sets how in-scope risky clicks are handled. Without an approver they always stop.
func (t *BrowserActTool) WithRiskGate(policy func() string, approve ActApprover) *BrowserActTool {
	t.riskPolicy, t.approve = policy, approve
	return t
}

func actRiskKey(target string) string { return "risk_" + target }

// addActRiskQuestions asks per click target because the chosen target is unknown until the same
// response arrives; one shared question could judge a different button than the one clicked.
func addActRiskQuestions(questions map[string]jev.Question, space actSpace) {
	for target, action := range space.Targets["CLICK"] {
		label := []rune(action.Label)
		questions[actRiskKey(target)] = jev.Question{Type: "noul",
			Instructions: fmt.Sprintf(actRiskQuestion, target, string(label[:min(len(label), 120)]))}
	}
}

func actRisk(answers map[string]jev.Answer, target string) (float64, error) {
	answer, ok := answers[actRiskKey(target)]
	if !ok || answer.Noul == nil || math.IsNaN(*answer.Noul) || *answer.Noul < 0 || *answer.Noul > 1 {
		return 0, fmt.Errorf("classifier returned no valid risk answer for element %s", target)
	}
	return *answer.Noul, nil
}

// gate returns an empty status when the action may run.
func (t *BrowserActTool) gate(ctx context.Context, params actParams, scope actScope, snap *actSnapshot, decision *actDecision) (string, *ActPendingAction, string) {
	if decision.Operation != "CLICK" && decision.Operation != "SELECT" {
		return "", nil, ""
	}
	impacts, certain := actLabelImpacts(decision.Action)
	if !certain && decision.Risk < actRiskThreshold {
		return "", nil, ""
	}

	names := make([]string, len(impacts))
	for i, impact := range impacts {
		names[i] = string(impact)
	}
	pending := &ActPendingAction{Operation: decision.Operation, Label: decision.Action.Label, Role: decision.Action.Role,
		Impact: strings.Join(names, "+"), Risk: decision.Risk, URL: snap.URL, Goal: params.Goal}
	if pending.Impact == "" {
		pending.Impact = ActImpactUnclassified
	}

	known := len(impacts) > 0
	named := scope.names(decision.Action.Label)
	if (known && !scope.covers(impacts)) || (!known && len(scope.allowed) == 0 && !named) {
		return "needs_approval", pending, "the goal does not ask for this risky action, nothing executed. " +
			"Ask the user before doing it any other way."
	}
	if t.riskPolicy != nil && t.riskPolicy() == ActRiskPolicyGoalAuthorizes {
		if known || (named && len(scope.allowed) > 0) {
			return "", nil, ""
		}
		return "needs_approval", pending, "the effect of this risky action is unclear, nothing executed. Ask the user."
	}
	if t.approve == nil {
		return "needs_approval", pending, "this risky action needs the user's approval, nothing executed. Ask the user."
	}
	if params.suspend != nil {
		defer params.suspend()()
	}
	if err := t.approve(ctx, *pending); err != nil {
		return "denied", pending, fmt.Sprintf("the action was not approved (%v), nothing executed. Do not do it any other way.", err)
	}
	return "", nil, ""
}

// actBudget is a wall-clock budget that suspend pauses, so waiting for a human does not consume it.
func actBudget(parent context.Context, limit time.Duration) (context.Context, func() func(), context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	deadline := time.Now().Add(limit)
	timer := time.AfterFunc(limit, cancel)
	suspend := func() func() {
		timer.Stop()
		left := time.Until(deadline)
		return func() {
			deadline = time.Now().Add(left)
			timer.Reset(left)
		}
	}
	return ctx, suspend, func() { timer.Stop(); cancel() }
}
