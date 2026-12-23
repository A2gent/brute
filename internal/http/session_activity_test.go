package http

import (
	"testing"
	"time"
)

const activityTestDelay = 20 * time.Millisecond

func newActivityTestServer(t *testing.T) *Server {
	t.Helper()
	server := &Server{}
	server.activity().delay = activityTestDelay
	return server
}

func awaitActivityCondition(t *testing.T, within time.Duration, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", description)
		}
		time.Sleep(time.Millisecond)
	}
}

func assertActivityConditionStaysFalse(t *testing.T, within time.Duration, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if condition() {
			t.Fatalf("%s unexpectedly became true", description)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func publishRuntimeToolEvent(server *Server, sessionID string, event ChatStreamEvent) {
	server.publishSessionEvent(sessionID, event)
}

func runtimeToolStarted(id, name, input string) ChatStreamEvent {
	return ChatStreamEvent{Type: "tool_started", RuntimeTool: &StreamRuntimeToolEvent{ID: id, Name: name, InputJSON: input}}
}

func runtimeToolCompleted(id, name string) ChatStreamEvent {
	return ChatStreamEvent{Type: "tool_completed", RuntimeTool: &StreamRuntimeToolEvent{ID: id, Name: name}}
}

func TestActivityComposingInputDoesNotPark(t *testing.T) {
	server := newActivityTestServer(t)
	publishRuntimeToolEvent(server, "s1", runtimeToolStarted("t1", "Bash", ""))
	assertActivityConditionStaysFalse(t, 8*activityTestDelay, "session waiting while composing", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
	server.publishSessionEvent("s1", ChatStreamEvent{Type: "tool_input_completed", RuntimeTool: &StreamRuntimeToolEvent{ID: "t1", Name: "Bash", InputJSON: `{"command":"go test"}`}})
	awaitActivityCondition(t, time.Second, "session waiting after input completed", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
	payload := server.activity().waitingPayload("s1")
	if payload.Tool != "Bash" || payload.Since == "" {
		t.Fatalf("waiting payload = %+v, want Bash with since", payload)
	}
}

func TestActivityParallelToolsKeepWaitingUntilLastCompletes(t *testing.T) {
	server := newActivityTestServer(t)
	publishRuntimeToolEvent(server, "s1", runtimeToolStarted("a", "Bash", `{"command":"a"}`))
	publishRuntimeToolEvent(server, "s1", runtimeToolStarted("b", "wait_until", `{}`))
	awaitActivityCondition(t, time.Second, "parallel tools waiting", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
	if payload := server.activity().waitingPayload("s1"); payload.Tool != "Bash" {
		t.Fatalf("waiting tool = %q, want first started Bash", payload.Tool)
	}
	server.publishSessionEvent("s1", ChatStreamEvent{Type: "tool_output", ToolResult: &StreamToolResultEvent{ToolCallID: "a", Name: "Bash", Content: "ok"}})
	if payload := server.activity().waitingPayload("s1"); payload == nil || payload.Tool != "wait_until" {
		t.Fatalf("waiting after first tool output = %+v, want wait_until", payload)
	}
	server.publishSessionEvent("s1", runtimeToolCompleted("b", "wait_until"))
	if payload := server.activity().waitingPayload("s1"); payload != nil {
		t.Fatalf("session still waiting after last tool completed: %+v", payload)
	}
}

func TestActivityTaskToolNeverParks(t *testing.T) {
	for _, name := range []string{"Task", "Agent", "task"} {
		t.Run(name, func(t *testing.T) {
			server := newActivityTestServer(t)
			publishRuntimeToolEvent(server, "s1", runtimeToolStarted("t", name, `{}`))
			assertActivityConditionStaysFalse(t, 8*activityTestDelay, name+" waiting", func() bool {
				return server.activity().waitingPayload("s1") != nil
			})
		})
	}
}

func TestActivityOtherToolNotTaskParks(t *testing.T) {
	server := newActivityTestServer(t)
	publishRuntimeToolEvent(server, "s1", runtimeToolStarted("t", "tasks", `{}`))
	awaitActivityCondition(t, time.Second, "tasks tool waiting", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
}

func TestActivityProgressDoesNotUnparkAndDeltaDoes(t *testing.T) {
	server := newActivityTestServer(t)
	publishRuntimeToolEvent(server, "s1", runtimeToolStarted("t", "Bash", `{"command":"sleep"}`))
	awaitActivityCondition(t, time.Second, "session parked", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
	for _, event := range []ChatStreamEvent{
		{Type: "tool_progress", ToolProgress: &StreamToolProgressEvent{ToolCallID: "t", ToolName: "Bash", Status: "running"}},
		{Type: "status", Status: "running"},
		{Type: "queue_updated"},
		{Type: "provider_trace"},
	} {
		server.publishSessionEvent("s1", event)
	}
	if payload := server.activity().waitingPayload("s1"); payload == nil {
		t.Fatal("progress/status event un-parked the session")
	}
	server.publishSessionEvent("s1", ChatStreamEvent{Type: "assistant_delta", TurnID: "turn", Delta: "still working"})
	if payload := server.activity().waitingPayload("s1"); payload != nil {
		t.Fatalf("delta did not un-park: %+v", payload)
	}
	awaitActivityCondition(t, time.Second, "session parked again after delta", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
}

func TestActivitySequentialEventsClearAndDrop(t *testing.T) {
	server := newActivityTestServer(t)
	publishRuntimeToolEvent(server, "s1", runtimeToolStarted("t", "Bash", `{}`))
	awaitActivityCondition(t, time.Second, "parked before step completed", func() bool {
		return server.activity().waitingPayload("s1") != nil
	})
	server.publishSessionEvent("s1", ChatStreamEvent{Type: "step_completed"})
	if payload := server.activity().waitingPayload("s1"); payload != nil {
		t.Fatalf("step_completed did not clear waiting: %+v", payload)
	}

	server.publishSessionEvent("s2", ChatStreamEvent{Type: "tool_executing", ToolCalls: []StreamToolCallEvent{
		{ID: "c1", Name: "bash"},
		{ID: "c2", Name: "read"},
	}})
	awaitActivityCondition(t, time.Second, "native tools parked", func() bool {
		return server.activity().waitingPayload("s2") != nil
	})
	if payload := server.activity().waitingPayload("s2"); payload.Tool != "bash" {
		t.Fatalf("native waiting tool = %q, want bash", payload.Tool)
	}
	server.publishSessionEvent("s2", ChatStreamEvent{Type: "tool_completed"})
	if payload := server.activity().waitingPayload("s2"); payload != nil {
		t.Fatalf("tool_completed cleared tools but session still waiting: %+v", payload)
	}

	server.publishSessionEvent("s3", runtimeToolStarted("t", "Bash", `{}`))
	awaitActivityCondition(t, time.Second, "s3 parked", func() bool {
		return server.activity().waitingPayload("s3") != nil
	})
	server.publishSessionEvent("s3", ChatStreamEvent{Type: "done"})
	if payload := server.activity().waitingPayload("s3"); payload != nil {
		t.Fatalf("done did not drop activity: %+v", payload)
	}
}
