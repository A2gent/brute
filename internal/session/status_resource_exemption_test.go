package session

import "testing"

const resourceExemptionTestKey = "ignore_resource_limits"

func TestSetStatusLeavingQueueDropsResourceExemption(t *testing.T) {
	for _, status := range []Status{StatusRunning, StatusPaused, StatusFailed, StatusDismissed, StatusCompleted} {
		sess := &Session{Status: StatusQueued, Metadata: map[string]interface{}{resourceExemptionTestKey: true}}
		sess.SetStatus(status)
		if _, ok := sess.Metadata[resourceExemptionTestKey]; ok {
			t.Fatalf("SetStatus(%s) kept %s", status, resourceExemptionTestKey)
		}
	}
}

func TestSetStatusStayingQueuedKeepsResourceExemption(t *testing.T) {
	sess := &Session{Status: StatusRunning, Metadata: map[string]interface{}{resourceExemptionTestKey: true}}
	sess.SetStatus(StatusQueued)
	if sess.Metadata[resourceExemptionTestKey] != true {
		t.Fatalf("SetStatus(queued) dropped %s before the first run", resourceExemptionTestKey)
	}
}
