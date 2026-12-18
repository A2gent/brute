package antigravitycli

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/A2gent/brute/internal/llm"
)

var conversationIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validConversationID(id string) bool {
	id = strings.TrimSpace(id)
	return id != "" && !strings.HasPrefix(id, "-") && conversationIDRe.MatchString(id)
}

func cursorToken(stored string) string {
	stored = strings.TrimSpace(stored)
	if i := strings.LastIndex(stored, "|"); i >= 0 {
		stored = stored[i+1:]
	}
	return strings.TrimSpace(stored)
}

func (c *Client) sessionScope(model string) string {
	sum := sha256.Sum256([]byte(c.options.Identity + "|" + c.options.Executable + "|" + c.options.WorkDir + "|" + model))
	return hex.EncodeToString(sum[:8])
}

func (c *Client) sessionCursor(model, conversationID string) string {
	if c.options.NoSessionPersistence {
		return ""
	}
	conversationID = strings.TrimSpace(conversationID)
	if !validConversationID(conversationID) {
		return ""
	}
	return c.sessionScope(model) + ":" + conversationID
}

func (c *Client) resumeConversationID(model, stored string) string {
	if c.options.NoSessionPersistence {
		return ""
	}
	scope, convID, ok := strings.Cut(cursorToken(stored), ":")
	if !ok || !validConversationID(convID) || scope != c.sessionScope(model) {
		return ""
	}
	return convID
}

func messagesFor(request *llm.ChatRequest, resumeID string) []llm.Message {
	if resumeID != "" {
		return request.Messages
	}
	if request.ProviderSessionCursor != "" && request.FullMessages != nil {
		return request.FullMessages()
	}
	return request.Messages
}

func promptFor(request *llm.ChatRequest, messages []llm.Message, resumeID string, bridge bool) string {
	if resumeID != "" {
		return buildResumePrompt(messages)
	}
	staged := *request
	staged.Messages = messages
	return buildPrompt(&staged, bridge)
}

func buildResumePrompt(messages []llm.Message) string {
	if len(messages) == 0 {
		return "Continue."
	}
	if len(messages) == 1 && isPlainUserMessage(messages[0]) {
		return strings.TrimSpace(messages[0].Content)
	}
	var b strings.Builder
	for _, msg := range messages {
		writeMessage(&b, msg)
	}
	return strings.TrimSpace(b.String())
}

func isPlainUserMessage(msg llm.Message) bool {
	return msg.Role == "user" && len(msg.ToolCalls) == 0 && len(msg.ToolResults) == 0 && len(msg.Images) == 0
}

func isResumeError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "resume") ||
		(strings.Contains(lower, "conversation") && (strings.Contains(lower, "not found") || strings.Contains(lower, "invalid") || strings.Contains(lower, "unknown")))
}
