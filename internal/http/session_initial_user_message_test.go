package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
)

func fetchSessionForInitialMessage(t *testing.T, server *Server, path string) SessionResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/"+path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	var result SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPaginatedSessionKeepsInitialUserMessage(t *testing.T) {
	server, _ := newBruteHTTPProxyTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	const pngData = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	sess.AddUserMessageWithImages("original request", []session.ImageAttachment{{Name: "a.png", MediaType: "image/png", DataBase64: pngData}})
	for i := 0; i < 8; i++ {
		sess.AddAssistantMessage(fmt.Sprintf("answer-%d", i), nil)
		sess.AddUserMessage(fmt.Sprintf("follow-up-%d", i))
	}
	sess.SetStatus(session.StatusCompleted)
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}

	full := fetchSessionForInitialMessage(t, server, sess.ID)
	latest := fetchSessionForInitialMessage(t, server, sess.ID+"?message_limit=3")
	older := fetchSessionForInitialMessage(t, server, sess.ID+"?message_limit=3&before_message="+latest.MessagePage.BeforeMessage)
	if len(latest.Messages) != 3 || !latest.MessagePage.HasMore || latest.Messages[0].ID == full.Messages[0].ID {
		t.Fatalf("expected a page without the first message: %+v", latest.Messages)
	}
	want, err := json.Marshal(full.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	for name, resp := range map[string]SessionResponse{"full": full, "latest": latest, "older": older} {
		got := resp.InitialUserMessage
		if got == nil || got.ID != sess.Messages[0].ID || got.Content != "original request" || len(got.Images) != 1 || got.Timestamp.IsZero() {
			t.Fatalf("%s: wrong initial message: %+v", name, got)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != string(want) {
			t.Fatalf("%s: initial message differs from transcript: %s != %s", name, raw, want)
		}
	}
	if light := fetchSessionForInitialMessage(t, server, sess.ID+"?include_messages=false"); light.InitialUserMessage != nil {
		t.Fatalf("include_messages=false returned a message: %+v", light.InitialUserMessage)
	}
}

func TestInitialUserMessageSkipsInternalMessages(t *testing.T) {
	internal := []session.Message{
		{Role: "user", Content: "delegated", Metadata: map[string]interface{}{"internal_handoff": true}},
		{Role: "user", Content: "delegated to sub-agent", Metadata: map[string]interface{}{"internal_handoff_kind": "subagent_delegation"}},
		{Role: "user", Content: "continue", Metadata: map[string]interface{}{"synthetic_continuation": true}},
		{Role: "user", Content: "steering note", Metadata: map[string]interface{}{"injected_during_run": true}},
		{Role: "user", Content: session.TransitionEarlierImagesMessage},
		{Role: "user", Content: session.TransitionContinuationPrompt},
		{Role: "user", Content: "  "},
		{Role: "assistant", Content: "summary"},
	}
	for _, withRequest := range []bool{true, false} {
		t.Run(fmt.Sprintf("withRequest=%v", withRequest), func(t *testing.T) {
			server, _ := newBruteHTTPProxyTestServer(t)
			sess, err := server.sessionManager.Create("build")
			if err != nil {
				t.Fatal(err)
			}
			messages := append([]session.Message(nil), internal...)
			if withRequest {
				messages = append(messages, session.Message{Role: "user", Content: "real request"})
			}
			messages = append(messages, session.Message{Role: "assistant", Content: "done"})
			start := time.Now().Add(-time.Hour)
			for i, msg := range messages {
				msg.Timestamp = start.Add(time.Duration(i) * time.Second)
				sess.AddMessage(msg)
			}
			sess.SetStatus(session.StatusCompleted)
			if err := server.sessionManager.Save(sess); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{"", "?message_limit=1"} {
				got := fetchSessionForInitialMessage(t, server, sess.ID+query).InitialUserMessage
				if withRequest && (got == nil || got.Content != "real request") {
					t.Fatalf("%q: internal message returned: %+v", query, got)
				}
				if !withRequest && got != nil {
					t.Fatalf("%q: expected no initial message, got %+v", query, got)
				}
			}
			if !withRequest {
				rec := httptest.NewRecorder()
				server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/"+sess.ID, nil))
				if !strings.Contains(rec.Body.String(), `"initial_user_message":null`) {
					t.Fatal("response must explicitly indicate that no initial user message was found")
				}
			}
		})
	}
}
