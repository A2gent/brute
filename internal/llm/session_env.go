package llm

import (
	"context"
	"os"
	"strings"
)

const SessionIDEnv = "A2GENT_SESSION_ID"

// WHY: a server restarted from inside a session would hand that session's marks to everything it
// starts, and tools that clean up after ended sessions would take the wrong processes for theirs.
func UnsetSessionMarks() {
	for _, name := range []string{SessionIDEnv, "CLAUDE_CODE_SESSION_ID", "CLAUDE_PID", "CLAUDE_CODE_CHILD_NOTES_DIR"} {
		_ = os.Unsetenv(name)
	}
}

func SessionIDFromContext(ctx context.Context) string {
	sessionID, _ := ctx.Value("session_id").(string)
	return strings.TrimSpace(sessionID)
}

func EnvWithSessionID(env []string, sessionID string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, SessionIDEnv+"=") {
			out = append(out, entry)
		}
	}
	if sessionID != "" {
		out = append(out, SessionIDEnv+"="+sessionID)
	}
	return out
}
