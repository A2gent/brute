package http

import (
	"encoding/json"
	"fmt"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func newStartedProjectSession(t *testing.T, server *Server, status session.Status, metadata map[string]interface{}) *session.Session {
	t.Helper()
	sess := newQueuedProjectSession(t, server, "fix /a/repo", metadata)
	sess.AddMessage(session.Message{
		Role: "assistant", Content: "reading /a/repo/x", Metadata: map[string]interface{}{"provider_session_cursor": "local", "keep": "yes", "runtime_tools": []interface{}{map[string]interface{}{"cwd": "/a/repo/sub"}}},
		ToolCalls: []session.ToolCall{{ID: "c1", Name: "read", Input: json.RawMessage(`{"path":"/a/repo/x","n":9007199254740993}`), ThoughtSignature: "sig"}},
	})
	sess.AddToolResult([]session.ToolResult{{ToolCallID: "c1", Name: "read", Content: "in /a/repo", Metadata: map[string]interface{}{"image_file": map[string]interface{}{"path": "/a/repo/i.png"}}}})
	sess.AddUserMessageWithImages("and this", []session.ImageAttachment{{Name: "q.png", MediaType: "image/png", DataBase64: transferTestImage}})
	sess.AddAssistantMessage("done", nil)
	sess.SetStatus(status)
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func addChildSession(t *testing.T, server *Server, parent *session.Session, status session.Status) *session.Session {
	t.Helper()
	child, err := server.sessionManager.CreateWithParent("build", parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	child.SetStatus(status)
	if err := server.sessionManager.Save(child); err != nil {
		t.Fatal(err)
	}
	return child
}

func TestTransferStartedSessionClonesHistory(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	for status, want := range map[session.Status]session.Status{
		session.StatusCompleted:     session.StatusCompleted,
		session.StatusFailed:        session.StatusFailed,
		session.StatusPaused:        session.StatusPaused,
		session.StatusInputRequired: session.StatusPaused,
		session.StatusQueued:        session.StatusPaused,
	} {
		t.Run(string(status), func(t *testing.T) {
			metadata := serialMetadata(true)
			metadata["provider"], metadata["model"] = "openai", "test-model"
			sess := newStartedProjectSession(t, server, status, metadata)
			child := addChildSession(t, server, sess, session.StatusCompleted)
			followUp := addChildSession(t, server, sess, session.StatusQueued)
			entry := storage.CompressionEntry{Hash: "h1", ToolName: "read", ToolCallID: "c1", Original: "long /a/repo/x", Compressed: "l /a/repo"}
			if err := server.sessionManager.SaveCompressionEntries(sess.ID, []storage.CompressionEntry{entry}); err != nil {
				t.Fatal(err)
			}

			out := transfer(t, server, sess.ID)
			if len(out.Moved) != 1 {
				t.Fatalf("result = %+v", out)
			}
			got, err := remote.sessionManager.Get(out.Moved[0].RemoteSessionID)
			if err != nil || got.Status != want || got.Title != "fix /remote/repo" || len(got.Messages) != 5 || got.Metadata["provider"] != "openai" || got.Metadata["model"] != "test-model" {
				t.Fatalf("remote = %+v, %v", got, err)
			}
			if sessionIsSerialQueuedAutoRun(got) || remote.sessionIsBusy(got) {
				t.Fatal("the remote session would start on its own")
			}
			for i, role := range []string{"user", "assistant", "tool", "user", "assistant"} {
				if got.Messages[i].Role != role || !got.Messages[i].Timestamp.Equal(sess.Messages[i].Timestamp) || got.Messages[i].ID == sess.Messages[i].ID {
					t.Errorf("message %d = %+v", i, got.Messages[i])
				}
			}
			for _, i := range []int{0, 3} {
				if len(got.Messages[i].Images) != 1 {
					t.Fatalf("message %d has no image", i)
				}
				if raw, err := got.Messages[i].Images[0].Read(); err != nil || len(raw) == 0 {
					t.Errorf("image of message %d: %v", i, err)
				}
			}
			call := got.Messages[1].ToolCalls[0]
			if string(call.Input) != `{"n":9007199254740993,"path":"/remote/repo/x"}` || call.ThoughtSignature != "" || got.Messages[2].ToolResults[0].Content != "in /remote/repo" {
				t.Errorf("tool call = %+v result = %+v", call, got.Messages[2].ToolResults)
			}
			if meta := got.Messages[1].Metadata; meta["provider_session_cursor"] != nil || meta["keep"] != "yes" || !strings.Contains(fmt.Sprint(meta["runtime_tools"]), "cwd:/remote/repo/sub") {
				t.Errorf("metadata = %v", meta)
			}
			if meta := got.Messages[2].ToolResults[0].Metadata; !strings.Contains(fmt.Sprint(meta), "path:/remote/repo/i.png") {
				t.Errorf("tool result metadata = %v", meta)
			}
			if original, err := remote.sessionManager.GetCompressionEntry(got.ID, "h1"); err != nil || original.Original != "long /remote/repo/x" || original.Compressed != "l /remote/repo" {
				t.Errorf("compression entry = %+v, %v", original, err)
			}

			local, err := server.sessionManager.Get(sess.ID)
			if err != nil || sessionArchivedAt(local) == nil || !sessionMovedToDevice(local) || local.Status == session.StatusQueued || len(local.Messages) != 5 {
				t.Fatalf("local = %+v, %v", local, err)
			}
			if kept := fmt.Sprint(local.Messages[1].Metadata, local.Messages[2].ToolResults[0].Metadata); !strings.Contains(kept, "/a/repo/sub") || !strings.Contains(kept, "/a/repo/i.png") {
				t.Errorf("local metadata changed: %s", kept)
			}
			if child, err = server.sessionManager.Get(child.ID); err != nil || sessionArchivedAt(child) == nil {
				t.Errorf("child = %+v, %v", child, err)
			}
			if followUp, err = server.sessionManager.Get(followUp.ID); err != nil || sessionArchivedAt(followUp) != nil || followUp.ParentID != nil {
				t.Errorf("follow-up = %+v, %v", followUp, err)
			}
		})
	}
}

func TestTransferStartedSessionSkipsBlocked(t *testing.T) {
	remote := newRemoteBrute(t)
	server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
	running := newStartedProjectSession(t, server, session.StatusRunning, nil)
	waiting := newStartedProjectSession(t, server, session.StatusWaitingExternal, nil)
	parent := newStartedProjectSession(t, server, session.StatusPaused, nil)
	addChildSession(t, server, parent, session.StatusRunning)
	pending := newStartedProjectSession(t, server, session.StatusPaused, nil)
	if _, err := server.sessionManager.QueuePendingMessage(pending.ID, "later", nil); err != nil {
		t.Fatal(err)
	}
	channel := newStartedProjectSession(t, server, session.StatusCompleted, nil)
	channel.AddUserMessageWithImagesAndMetadata("hi", nil, map[string]interface{}{session.MessageLLMContentKey: "context"})
	if err := server.sessionManager.Save(channel); err != nil {
		t.Fatal(err)
	}
	agent := newStartedProjectSession(t, server, session.StatusCompleted, map[string]interface{}{"unified_agent_id": "absent"})

	out := transfer(t, server, running.ID, waiting.ID, parent.ID, pending.ID, channel.ID, agent.ID)
	for id, want := range map[string]string{running.ID: "is running", waiting.ID: "is running", parent.ID: "child session is still running", pending.ID: "waiting to be sent", channel.ID: "channel context", agent.ID: "Unified agent not found: absent"} {
		if reason := skippedReason(out, id); !strings.Contains(reason, want) {
			t.Errorf("reason = %q, want %q", reason, want)
		}
		if local, err := server.sessionManager.Get(id); err != nil || sessionArchivedAt(local) != nil {
			t.Errorf("local = %+v, %v", local, err)
		}
	}
	if left, err := remote.sessionManager.List(); err != nil || len(out.Moved) != 0 || len(left) != 0 {
		t.Fatalf("moved = %+v remote = %d, %v", out.Moved, len(left), err)
	}
}

func TestTransferStartedSessionKeepsLocalWithoutConfirmedHistory(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		reason  string
		deletes int
	}{
		"old remote":      {stdhttp.StatusMethodNotAllowed, "", "update it first", 0},
		"partial history": {stdhttp.StatusCreated, `{"id":"s1","status":"paused","message_count":2}`, "only 2 of 5 messages arrived", 1},
	} {
		t.Run(name, func(t *testing.T) {
			deletes := 0
			remote := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
				switch {
				case r.URL.Path == "/projects":
					_, _ = io.WriteString(w, `[{"id":"rp","folder":"/remote/repo"}]`)
				case r.Method == stdhttp.MethodDelete && r.URL.Path == "/sessions/s1":
					deletes++
					w.WriteHeader(stdhttp.StatusNoContent)
				case r.Method == stdhttp.MethodPost && r.URL.Path == "/sessions/import":
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}))
			defer remote.Close()
			server := newRemoteSessionsLocalServer(t, map[string]string{"r": remote.URL})
			sess := newStartedProjectSession(t, server, session.StatusCompleted, nil)
			out := transfer(t, server, sess.ID)
			if len(out.Moved) != 0 || !strings.Contains(skippedReason(out, sess.ID), tc.reason) || deletes != tc.deletes {
				t.Fatalf("result = %+v deletes = %d", out, deletes)
			}
			if local, err := server.sessionManager.Get(sess.ID); err != nil || local.Status != session.StatusCompleted || sessionArchivedAt(local) != nil || sessionMovedToDevice(local) {
				t.Fatalf("local = %+v, %v", local, err)
			}
		})
	}
}
