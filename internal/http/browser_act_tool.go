package http

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/A2gent/brute/internal/approval"
	"github.com/A2gent/brute/internal/tools"
	"github.com/A2gent/brute/internal/tools/integrationtools"
)

const browserActApprovalMargin = 10 * time.Second

// registerBrowserActTool opts the Jev-driven browser loop in. It shares the registered
// browser_chrome instance so both tools contend for the same Chrome operation gate; without that
// shared instance the loop could interleave with plain browser_chrome calls mid-sequence.
func (s *Server) registerBrowserActTool(manager *tools.Manager) {
	if s == nil || manager == nil {
		return
	}
	if s.config == nil || !s.config.Tools.BrowserActEnabled {
		manager.Unregister("browser_act")
		return
	}
	client, _ := s.systemOneClient()
	if client == nil {
		// Unlike relevance_gate there is no lossless fallback: no classifier means no loop, so the
		// tool is simply absent and browser_chrome stays the way to drive the browser.
		manager.Unregister("browser_act")
		return
	}
	registered, ok := manager.Get("browser_chrome")
	if !ok {
		manager.Unregister("browser_act")
		return
	}
	chrome, ok := registered.(*integrationtools.BrowserChromeTool)
	if !ok {
		manager.Unregister("browser_act")
		return
	}
	manager.Register(integrationtools.NewBrowserActTool(chrome, client).WithRiskGate(s.browserActRiskPolicy, s.approveBrowserAct))
}

func (s *Server) browserActRiskPolicy() string {
	if s.config.Tools.BrowserActGoalAuthorizes {
		return integrationtools.ActRiskPolicyGoalAuthorizes
	}
	return integrationtools.ActRiskPolicyWaitForApproval
}

// approveBrowserAct shows the standard approval card and blocks until the user decides. The impact is
// part of the tool name so "allow for session" on a send does not also allow payments.
func (s *Server) approveBrowserAct(ctx context.Context, action integrationtools.ActPendingAction) error {
	sessionID, _ := ctx.Value("session_id").(string)
	broker, err := s.ApprovalBrokerForSession(sessionID)
	if err != nil {
		return fmt.Errorf("no session to ask for approval: %w", err)
	}
	input, err := json.Marshal(action)
	if err != nil {
		return err
	}
	timeout := approval.DefaultLimits().DefaultTimeout
	if deadline, ok := tools.CallDeadline(ctx); ok {
		// Leave time to click and report before the calling CLI gives up on the tool call.
		if timeout = min(timeout, time.Until(deadline)-browserActApprovalMargin); timeout <= 0 {
			return approval.ErrTimedOut
		}
	}
	toolName := "browser_act: " + action.Impact
	if action.Impact == integrationtools.ActImpactUnclassified {
		// "Allow for session" on one unclear button must not cover every other unclear button.
		sum := sha256.Sum256([]byte(action.Goal + "\n" + action.URL + "\n" + action.Label))
		toolName += fmt.Sprintf(" #%x", sum[:4])
	}
	result, err := broker.Request(ctx, approval.RequestParams{
		SessionID: sessionID,
		ToolName:  toolName,
		Input:     input,
		Reason:    fmt.Sprintf("Click %q on %s", action.Label, action.URL),
		Timeout:   timeout,
	})
	if err != nil {
		return err
	}
	if result.Decision == approval.DecisionDeny {
		return errors.New("denied by the user")
	}
	return nil
}
