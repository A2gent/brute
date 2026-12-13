package session

import "testing"

func TestProviderTransitionTimelineAnchorIsImmutable(t *testing.T) {
	s := New("test")
	s.AddUserMessage("task")
	tr, _ := NewProviderTransition("ab", ProviderEndpoint{Provider: "a"}, ProviderEndpoint{Provider: "b"}, "manual", "switch_auto")
	PutProviderTransition(s, tr)
	anchor := s.Messages[0].ID
	if tr.Timeline == nil || tr.Timeline.AfterMessageID != anchor || tr.Timeline.MessageCount != 1 {
		t.Fatalf("missing anchor: %+v", tr)
	}
	s.AddAssistantMessage("b response", nil)
	tr.Phase = "completed"
	PutProviderTransition(s, tr)
	restored := CurrentProviderTransition(s)
	if restored.Timeline.AfterMessageID != anchor || restored.Timeline.MessageCount != 1 {
		t.Fatalf("anchor moved: %+v", restored)
	}
	if len(s.Messages) != 2 {
		t.Fatal("notice entered conversational context")
	}
}

func TestSettlePausedProviderTransitionKeepsPendingConsent(t *testing.T) {
	s := &Session{}
	pending, _ := NewProviderTransition("a", ProviderEndpoint{}, ProviderEndpoint{Provider: "x"}, "manual", "confirm")
	pending.Phase = "paused"
	PutProviderTransition(s, pending)
	if SettlePausedProviderTransition(s, "user") != nil || CurrentProviderTransition(s).Phase != "paused" {
		t.Fatal("pending consent must stay explicit")
	}
	for _, outcome := range []string{"selected", "responding"} {
		paused, _ := NewProviderTransition("b-"+outcome, ProviderEndpoint{}, ProviderEndpoint{Provider: "x"}, "manual", "compact_auto")
		paused.Phase, paused.TargetOutcome = "paused", outcome
		PutProviderTransition(s, paused)
		got := SettlePausedProviderTransition(s, "user")
		if got == nil || !CurrentProviderTransition(s).Terminal() || got.TargetOutcome != "failed" || got.Reason != "user" {
			t.Fatalf("paused transition not settled: %+v", got)
		}
	}
}

func TestPausedPendingTransitionCanStillBeDecided(t *testing.T) {
	tr, _ := NewProviderTransition("a", ProviderEndpoint{}, ProviderEndpoint{Provider: "x"}, "manual", "confirm")
	tr.Phase = "paused"
	if changed, err := tr.Decide("reject"); err != nil || !changed || tr.Phase != "rejected" {
		t.Fatalf("paused consent must stay decidable: %v %+v", err, tr)
	}
}
