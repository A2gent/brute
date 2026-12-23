package http

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/approval"
	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/tools"
	"github.com/A2gent/brute/internal/tools/integrationtools"
)

func TestBrowserActRegistration(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv(disableToolsByDefaultSettingKey, "false")
	t.Setenv(syncDisabledToolsFromEnvSettingKey, "false")
	server, _ := newClassifyRegistrationTestServer(t, config.Provider{APIKey: "key"}, nil)

	// Off by default: the prototype must not appear in tool definitions unless opted in.
	if _, ok := server.toolManager.Get("browser_act"); ok {
		t.Fatal("browser_act must not be registered without the config flag")
	}

	server.config.Tools.BrowserActEnabled = true
	server.registerBrowserActTool(server.toolManager)
	if _, ok := server.toolManager.Get("browser_act"); !ok {
		t.Fatal("browser_act must register when enabled with credentials")
	}

	// Without a classifier there is no loop, so the tool is absent rather than degraded.
	server.config.Providers["jev"] = config.Provider{}
	server.registerBrowserActTool(server.toolManager)
	if _, ok := server.toolManager.Get("browser_act"); ok {
		t.Fatal("browser_act must unregister without Jev credentials")
	}
	if _, ok := server.toolManager.Get("browser_chrome"); !ok {
		t.Fatal("browser_act registration must never remove browser_chrome")
	}
}

func TestBrowserActApprovalUsesSessionBroker(t *testing.T) {
	server, _ := newClassifyRegistrationTestServer(t, config.Provider{}, nil)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), "session_id", sess.ID)
	send := integrationtools.ActPendingAction{Label: "Send", Impact: "send", URL: "https://mail.test/"}

	decide := func(decision approval.Decision) error {
		done := make(chan error, 1)
		go func() { done <- server.approveBrowserAct(ctx, send) }()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if pending := server.approvalBroker.PendingForSession(sess.ID); len(pending) == 1 {
				if err := server.approvalBroker.Resolve(pending[0].ID, sess.ID, decision); err != nil {
					t.Fatal(err)
				}
				return <-done
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("no approval card was raised")
		return nil
	}
	if err := decide(approval.DecisionDeny); err == nil {
		t.Fatal("deny must block the click")
	}
	if err := decide(approval.DecisionAllowOnce); err != nil {
		t.Fatalf("allow once: %v", err)
	}
	if err := decide(approval.DecisionAllowSession); err != nil {
		t.Fatalf("allow session: %v", err)
	}
	if err := server.approveBrowserAct(ctx, send); err != nil {
		t.Fatalf("send was allowed for the session: %v", err)
	}
	if server.approvalBroker.SessionAllowed(sess.ID, "browser_act: pay") {
		t.Fatal("allowing send for the session must not allow payments")
	}
	if err := server.approveBrowserAct(context.Background(), send); err == nil {
		t.Fatal("without a session nobody can approve")
	}
	unclear := send
	unclear.Impact = integrationtools.ActImpactUnclassified
	unclear.Goal = "Delete project X"
	send = unclear
	if err := decide(approval.DecisionAllowSession); err != nil {
		t.Fatal(err)
	}
	send.Goal = "Send the message"
	if err := decide(approval.DecisionDeny); err == nil {
		t.Fatal("allowing one unclear action for the session must not cover another goal")
	}
	expired := tools.WithCallDeadline(ctx, time.Now())
	pay := send
	pay.Impact = "pay"
	if err := server.approveBrowserAct(expired, pay); !errors.Is(err, approval.ErrTimedOut) {
		t.Fatalf("expected a timeout before the CLI deadline, got %v", err)
	}
}
