package http

import (
	"testing"

	"github.com/A2gent/brute/internal/session"
)

func TestSessionResponseDoesNotShareMetadataWithLiveSession(t *testing.T) {
	server, _ := newBruteHTTPProxyTestServer(t)
	newMetadata := func() map[string]interface{} {
		return map[string]interface{}{
			"key":    "before",
			"nested": map[string]interface{}{"key": "before"},
			"list":   []interface{}{map[string]interface{}{"key": "before"}},
		}
	}
	sess := session.New("build")
	sess.Metadata = newMetadata()
	sess.Messages = []session.Message{{
		ID:          "message",
		Role:        "tool",
		Metadata:    newMetadata(),
		ToolResults: []session.ToolResult{{ToolCallID: "call", Metadata: newMetadata()}},
	}}

	resp := server.sessionToResponse(sess)

	for _, live := range []map[string]interface{}{sess.Metadata, sess.Messages[0].Metadata, sess.Messages[0].ToolResults[0].Metadata} {
		live["key"] = "after"
		live["nested"].(map[string]interface{})["key"] = "after"
		live["list"].([]interface{})[0].(map[string]interface{})["key"] = "after"
	}

	for name, got := range map[string]map[string]interface{}{
		"session":     resp.Metadata,
		"message":     resp.Messages[0].Metadata,
		"tool result": resp.Messages[0].ToolResults[0].Metadata,
	} {
		nested := got["nested"].(map[string]interface{})["key"]
		listed := got["list"].([]interface{})[0].(map[string]interface{})["key"]
		if got["key"] != "before" || nested != "before" || listed != "before" {
			t.Errorf("%s metadata follows the live session: %v", name, got)
		}
	}
}
