package http

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

const (
	pendingTestText = `{"type":"message","content":[{"type":"output_text","text":"done"}]}`
	pendingTestTool = `{"type":"function_call","call_id":"call_1","name":"missing_tool","arguments":"{}"}`
)

func newPendingTestServer(t *testing.T, respond func(body string) string) *Server {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		output := respond(string(body))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp\",\"status\":\"completed\",\"output\":[%s],\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\ndata: [DONE]\n\n", output)
	}))
	t.Cleanup(provider.Close)
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()
	cfg.ActiveProvider = string(config.ProviderOpenAI)
	cfg.LLMRetries = 1
	cfg.Providers[string(config.ProviderOpenAI)] = config.Provider{APIKey: "test-key", BaseURL: provider.URL + "/v1", Model: "test-model"}
	return NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), session.NewManager(store), store, speechcache.New(0), 0)
}

func savePendingTestSession(t *testing.T, server *Server, status session.Status, messages ...string) *session.Session {
	t.Helper()
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	for i, message := range messages {
		if i%2 == 0 {
			sess.AddUserMessage(message)
		} else {
			sess.AddAssistantMessage(message, nil)
		}
	}
	sess.SetStatus(status)
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func postPendingTest(server *Server, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return rec
}

func countUserMessages(sess *session.Session, content string) int {
	count := 0
	for _, message := range sess.Messages {
		if message.Role == "user" && message.Content == content {
			count++
		}
	}
	return count
}

func waitPendingTestSession(t *testing.T, server *Server, id string, ready func(*session.Session) bool) *session.Session {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		sess, err := server.sessionManager.Get(id)
		if err == nil && ready(sess) {
			waitForBackgroundRunDone(t, server, id)
			return sess
		}
		if time.Now().After(deadline) {
			t.Fatalf("session did not reach the expected state: %+v", sess)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func lastMessageIs(role string) func(*session.Session) bool {
	return func(sess *session.Session) bool {
		last := sess.GetLastMessage()
		return sess.Status == session.StatusCompleted && last != nil && last.Role == role
	}
}

func TestSteeredMessageSurvivesToolCallAndReachesModel(t *testing.T) {
	started, proceed := make(chan struct{}), make(chan struct{})
	calls := 0
	reached := make(chan bool, 8)
	server := newPendingTestServer(t, func(body string) string {
		calls++
		if calls == 1 {
			close(started)
			<-proceed
			return pendingTestTool
		}
		reached <- strings.Contains(body, "steered text")
		return pendingTestText
	})
	sess := savePendingTestSession(t, server, session.StatusCompleted, "first", "answer")

	if rec := postPendingTest(server, "/sessions/"+sess.ID+"/queue", `{"message":"task"}`); rec.Code != http.StatusOK {
		t.Fatalf("queue: %d %s", rec.Code, rec.Body.String())
	}
	<-started
	rec := postPendingTest(server, "/sessions/"+sess.ID+"/queue", `{"message":"steered text"}`)
	var queued struct {
		Messages []PendingMessageResponse `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil || len(queued.Messages) != 1 {
		t.Fatalf("queue: %v %s", err, rec.Body.String())
	}
	if rec := postPendingTest(server, "/sessions/"+sess.ID+"/queue/"+queued.Messages[0].ID+"/steer", ""); rec.Code != http.StatusOK {
		t.Fatalf("steer: %d %s", rec.Code, rec.Body.String())
	}
	close(proceed)

	if !<-reached {
		t.Fatal("the model did not receive the steered message")
	}
	fresh := waitPendingTestSession(t, server, sess.ID, lastMessageIs("assistant"))
	if got := countUserMessages(fresh, "steered text"); got != 1 {
		t.Fatalf("steered message stored %d times, want 1", got)
	}
}

func TestQueuedMessageWaitsForFinishingRunLease(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	sess := savePendingTestSession(t, server, session.StatusCompleted, "first", "answer")
	_, release, err := server.sessionManager.AcquireRun(t.Context(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := postPendingTest(server, "/sessions/"+sess.ID+"/queue", `{"message":"later"}`); rec.Code != http.StatusOK {
		t.Fatalf("queue: %d %s", rec.Code, rec.Body.String())
	}
	time.Sleep(150 * time.Millisecond)
	release()
	waitPendingTestSession(t, server, sess.ID, func(sess *session.Session) bool {
		return countUserMessages(sess, "later") == 1 && lastMessageIs("assistant")(sess)
	})
}

func TestDrainAnswersNoteInjectedAsRunEnded(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	sess := savePendingTestSession(t, server, session.StatusCompleted, "first", "answer")
	if _, err := server.sessionManager.InjectUserMessage(sess.ID, "late note", nil); err != nil {
		t.Fatal(err)
	}
	server.drainSessionPendingMessages(sess.ID)
	fresh := waitPendingTestSession(t, server, sess.ID, lastMessageIs("assistant"))
	if got := countUserMessages(fresh, "late note"); got != 1 {
		t.Fatalf("late note stored %d times, want 1", got)
	}
}

func TestSteerOnQueuedSessionExtendsItsPrompt(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	sess := savePendingTestSession(t, server, session.StatusQueued, "original task")
	msg, err := server.sessionManager.QueuePendingMessage(sess.ID, "one more detail", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec := postPendingTest(server, "/sessions/"+sess.ID+"/queue/"+msg.ID+"/steer", ""); rec.Code != http.StatusOK {
		t.Fatalf("steer: %d %s", rec.Code, rec.Body.String())
	}
	fresh, err := server.sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != session.StatusQueued || len(fresh.Messages) != 1 || fresh.Messages[0].Content != "original task\n\none more detail" {
		t.Fatalf("status=%s messages=%+v", fresh.Status, fresh.Messages)
	}
}

func TestChatStreamKeepsRepeatedAnswerAfterCompletedTurn(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	sess := savePendingTestSession(t, server, session.StatusCompleted, "yes", "answer")
	if rec := postPendingTest(server, "/sessions/"+sess.ID+"/chat/stream", `{"message":"yes"}`); rec.Code != http.StatusOK {
		t.Fatalf("chat: %d %s", rec.Code, rec.Body.String())
	}
	fresh := waitPendingTestSession(t, server, sess.ID, lastMessageIs("assistant"))
	if got := countUserMessages(fresh, "yes"); got != 2 {
		t.Fatalf("repeated message stored %d times, want 2", got)
	}
}

func TestUpdatePendingMessageContent(t *testing.T) {
	server := newPendingTestServer(t, func(string) string { return pendingTestText })
	sess := savePendingTestSession(t, server, session.StatusRunning, "first")
	msg, err := server.sessionManager.QueuePendingMessage(sess.ID, "before", nil)
	if err != nil {
		t.Fatal(err)
	}

	patch := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body)))
		return rec
	}

	if rec := patch("/sessions/"+sess.ID+"/queue/"+msg.ID, `{"message":"   "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty update: got %d, want 400", rec.Code)
	}
	if rec := patch("/sessions/"+sess.ID+"/queue/missing", `{"message":"after"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing update: got %d, want 404", rec.Code)
	}

	rec := patch("/sessions/"+sess.ID+"/queue/"+msg.ID, `{"message":"after"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Messages []PendingMessageResponse `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Messages) != 1 || resp.Messages[0].Content != "after" {
		t.Fatalf("response = %v %s", err, rec.Body.String())
	}
}

func TestProviderSwitchRunOfDirectAgentSessionIsRunningAndSteerable(t *testing.T) {
	started, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(release)
	calls := 0
	reached := make(chan bool, 8)
	server := newPendingTestServer(t, func(body string) string {
		calls++
		if calls == 1 {
			close(started)
			<-proceed
			return pendingTestTool
		}
		reached <- strings.Contains(body, "steered text")
		return pendingTestText
	})
	sess := savePendingTestSession(t, server, session.StatusPaused, "task", "partial")
	sess.Metadata["unified_agent_id"] = "dev-coder"
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}

	rec := postPendingTest(server, "/sessions/"+sess.ID+"/provider-transitions", `{"id":"switch","provider":"openai","model":"other-model","mode":"switch_auto"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("switch: %d %s", rec.Code, rec.Body.String())
	}
	<-started
	if fresh, _ := server.sessionManager.Get(sess.ID); fresh.Status != session.StatusRunning {
		t.Fatalf("status during switch run = %s, want running", fresh.Status)
	}
	rec = postPendingTest(server, "/sessions/"+sess.ID+"/queue", `{"message":"steered text"}`)
	var queued struct {
		Messages []PendingMessageResponse `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil || len(queued.Messages) != 1 {
		t.Fatalf("queue: %v %s", err, rec.Body.String())
	}
	if rec := postPendingTest(server, "/sessions/"+sess.ID+"/queue/"+queued.Messages[0].ID+"/steer", ""); rec.Code != http.StatusOK {
		t.Fatalf("steer: %d %s", rec.Code, rec.Body.String())
	}
	release()

	if !<-reached {
		t.Fatal("the model did not receive the steered message")
	}
	waitPendingTestSession(t, server, sess.ID, lastMessageIs("assistant"))
}
