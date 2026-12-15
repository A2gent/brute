package http

import (
	"errors"
	"testing"

	"github.com/A2gent/brute/internal/session"
)

func TestAddRequestFailedAssistantMessageAppendsForNewFailure(t *testing.T) {
	sess := session.New("test-agent")
	addRequestFailedAssistantMessage(sess, errors.New("provider unavailable"))

	if len(sess.Messages) != 1 {
		t.Fatalf("message count = %d, want 1", len(sess.Messages))
	}
	if got, want := sess.Messages[0].Content, "Request failed: provider unavailable"; got != want {
		t.Fatalf("message content = %q, want %q", got, want)
	}
}

func TestAddRequestFailedAssistantMessageSkipsDuplicateAgentFailure(t *testing.T) {
	sess := session.New("test-agent")
	const message = "Agent stopped after reaching maximum step limit (50) before producing a final answer."
	sess.AddAssistantMessage(message, nil)

	addRequestFailedAssistantMessage(sess, errors.New(message))

	if len(sess.Messages) != 1 {
		t.Fatalf("message count = %d, want 1", len(sess.Messages))
	}
	if got := sess.Messages[0].Content; got != message {
		t.Fatalf("message content = %q, want %q", got, message)
	}
}

func TestAddRequestFailedAssistantMessageSkipsDuplicateRequestFailure(t *testing.T) {
	sess := session.New("test-agent")
	const message = "Request failed: provider unavailable"
	sess.AddAssistantMessage(message, nil)

	addRequestFailedAssistantMessage(sess, errors.New("provider unavailable"))

	if len(sess.Messages) != 1 {
		t.Fatalf("message count = %d, want 1", len(sess.Messages))
	}
}

func TestAddDirectAgentFailedAssistantMessageSkipsChildFailureOfSameRun(t *testing.T) {
	runErr := errors.New("Agent error: LLM error: claude_code failed after its own tools already ran: exit status 1")
	childFailure := "Request failed: LLM error: claude_code failed after its own tools already ran: exit status 1"

	t.Run("marked child failure", func(t *testing.T) {
		sess := session.New("test-agent")
		sess.AddUserMessage("do it")
		sess.AddAssistantMessageWithMetadata(childFailure, nil, map[string]interface{}{runFailureMetadataKey: true})

		addDirectAgentFailedAssistantMessage(sess, runErr)

		if len(sess.Messages) != 2 {
			t.Fatalf("message count = %d, want 2", len(sess.Messages))
		}
	})

	t.Run("unmarked child failure from older runtime", func(t *testing.T) {
		sess := session.New("test-agent")
		sess.AddUserMessage("do it")
		sess.AddAssistantMessage(childFailure, nil)

		addDirectAgentFailedAssistantMessage(sess, runErr)

		if len(sess.Messages) != 2 {
			t.Fatalf("message count = %d, want 2", len(sess.Messages))
		}
	})

	t.Run("failure from previous turn", func(t *testing.T) {
		sess := session.New("test-agent")
		sess.AddUserMessage("first")
		sess.AddAssistantMessageWithMetadata(childFailure, nil, map[string]interface{}{runFailureMetadataKey: true})
		sess.AddUserMessage("retry")

		addDirectAgentFailedAssistantMessage(sess, runErr)

		if len(sess.Messages) != 4 {
			t.Fatalf("message count = %d, want 4", len(sess.Messages))
		}
		last := sess.Messages[3]
		if want := "Agent failed: " + runErr.Error(); last.Content != want {
			t.Fatalf("message content = %q, want %q", last.Content, want)
		}
		if marked, _ := last.Metadata[runFailureMetadataKey].(bool); !marked {
			t.Fatalf("agent failure is missing %s marker", runFailureMetadataKey)
		}
	})
}

func TestRequestFailureMarkerSurvivesDirectAgentCopy(t *testing.T) {
	sess := session.New("test-agent")
	addRequestFailedAssistantMessage(sess, errors.New("provider unavailable"))

	if got := runtimeMetadataOnly(sess.Messages[0].Metadata)[runFailureMetadataKey]; got != true {
		t.Fatalf("copied metadata %s = %v, want true", runFailureMetadataKey, got)
	}
}
