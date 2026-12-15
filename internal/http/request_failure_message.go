package http

import (
	"fmt"
	"strings"

	"github.com/A2gent/brute/internal/session"
)

const runFailureMetadataKey = "runtime_run_failure"

const requestFailedPrefix = "Request failed: "

func addRequestFailedAssistantMessage(sess *session.Session, err error) {
	if sess == nil || err == nil {
		return
	}
	errText := strings.TrimSpace(err.Error())
	if errText == "" {
		return
	}
	message := requestFailedPrefix + errText
	if latestAssistantMessageMatches(sess, errText) || latestAssistantMessageMatches(sess, message) {
		return
	}
	sess.AddAssistantMessageWithMetadata(message, nil, map[string]interface{}{runFailureMetadataKey: true})
}

func addDirectAgentFailedAssistantMessage(sess *session.Session, err error) {
	if sess == nil || err == nil {
		return
	}
	if currentTurnHasRunFailure(sess, err.Error()) {
		return
	}
	sess.AddAssistantMessageWithMetadata(fmt.Sprintf("Agent failed: %s", err.Error()), nil, map[string]interface{}{runFailureMetadataKey: true})
}

func currentTurnHasRunFailure(sess *session.Session, errText string) bool {
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		msg := sess.Messages[i]
		if msg.Role == "user" && !injectedDuringRun(msg.Metadata) {
			return false
		}
		if msg.Role != "assistant" {
			continue
		}
		if marked, _ := msg.Metadata[runFailureMetadataKey].(bool); marked {
			return true
		}
		content := strings.TrimSpace(msg.Content)
		if detail, ok := strings.CutPrefix(content, requestFailedPrefix); ok && strings.TrimSpace(detail) != "" && strings.Contains(errText, strings.TrimSpace(detail)) {
			return true
		}
	}
	return false
}

func latestAssistantMessageMatches(sess *session.Session, content string) bool {
	want := strings.TrimSpace(content)
	if sess == nil || want == "" {
		return false
	}
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		msg := sess.Messages[i]
		if msg.Role != "assistant" {
			continue
		}
		return strings.TrimSpace(msg.Content) == want
	}
	return false
}
