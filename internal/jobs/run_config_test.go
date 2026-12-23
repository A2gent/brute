package jobs

import (
	"testing"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func TestApplyRunConfigToSessionIgnoreResourceLimits(t *testing.T) {
	on := session.New("build")
	ApplyRunConfigToSession(on, &storage.RecurringJob{IgnoreResourceLimits: true})
	if on.Metadata[SessionIgnoreResourceLimitsKey] != true {
		t.Fatalf("%s = %#v, want true", SessionIgnoreResourceLimitsKey, on.Metadata[SessionIgnoreResourceLimitsKey])
	}

	off := session.New("build")
	ApplyRunConfigToSession(off, &storage.RecurringJob{})
	if _, ok := off.Metadata[SessionIgnoreResourceLimitsKey]; ok {
		t.Fatalf("%s set for a job without the option", SessionIgnoreResourceLimitsKey)
	}
}

func TestApplyRunConfigToSessionAgent(t *testing.T) {
	sess := session.New("build")
	job := &storage.RecurringJob{
		RunTarget:       RunTargetAgent,
		LaunchAgentID:   "agent-1",
		LaunchAgentName: "Reviewer",
		LaunchAgentRun:  "docker",
		UnifiedAgentID:  "agent-1",
		LLMProvider:     "openai",
	}

	ApplyRunConfigToSession(sess, job)

	if sess.Metadata["launch_target"] != RunTargetAgent {
		t.Fatalf("launch_target = %#v, want agent", sess.Metadata["launch_target"])
	}
	if sess.Metadata["unified_agent_id"] != "agent-1" {
		t.Fatalf("unified_agent_id = %#v", sess.Metadata["unified_agent_id"])
	}
	if sess.Metadata["launch_agent_name"] != "Reviewer" {
		t.Fatalf("launch_agent_name = %#v", sess.Metadata["launch_agent_name"])
	}
}
