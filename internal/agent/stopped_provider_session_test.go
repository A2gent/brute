package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/llm/claudecli"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

const stoppedProviderIdentity = "claude:stopped-test"

type stoppedProviderSessionLLM struct {
	requests   []*llm.ChatRequest
	stopEvents []llm.StreamEvent
	beforeStop func()
	cancel     context.CancelFunc
}

func (m *stoppedProviderSessionLLM) Chat(context.Context, *llm.ChatRequest) (*llm.ChatResponse, error) {
	return nil, errors.New("unexpected non-streaming call")
}

func (m *stoppedProviderSessionLLM) ChatStream(ctx context.Context, request *llm.ChatRequest, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error) {
	m.requests = append(m.requests, request)
	if len(m.requests) > 1 {
		return &llm.ChatResponse{Content: "follow up answer"}, nil
	}
	for _, ev := range m.stopEvents {
		if err := onEvent(ev); err != nil {
			return nil, err
		}
	}
	if m.beforeStop != nil {
		m.beforeStop()
	}
	m.cancel()
	return nil, ctx.Err()
}

func newStoppedProviderSessionFixture(t *testing.T) (*session.Manager, *session.Session, *stoppedProviderSessionLLM, *Agent) {
	t.Helper()
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sm := session.NewManager(store)
	sess, err := sm.Create("test-agent")
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	fake := &stoppedProviderSessionLLM{}
	ag := New(Config{
		MaxSteps:                5,
		UseProviderSession:      true,
		ProviderSessionIdentity: stoppedProviderIdentity,
	}, fake, tools.NewManager(t.TempDir()), sm)
	return sm, sess, fake, ag
}

func runStoppedProviderTurn(t *testing.T, ag *Agent, sess *session.Session, fake *stoppedProviderSessionLLM, task string, onEvent func(Event)) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake.cancel = cancel
	_, _, err := ag.RunWithEvents(ctx, sess, task, onEvent)
	return err
}

func stoppedProviderSessionEvent(raw string, caughtUp bool) llm.StreamEvent {
	return llm.StreamEvent{
		Type:                    llm.StreamEventProviderSession,
		ProviderSessionCursor:   claudecli.BindProviderSessionCursor(stoppedProviderIdentity, raw),
		ProviderSessionCaughtUp: caughtUp,
	}
}

func requireStoppedProviderSessionPaused(t *testing.T, sess *session.Session, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped run error = %v, want context.Canceled", err)
	}
	if sess.Status != session.StatusPaused {
		t.Fatalf("session status = %s, want paused", sess.Status)
	}
}

func requireRequestContainsOnly(t *testing.T, request *llm.ChatRequest, wantCursor string, wantContents ...string) {
	t.Helper()
	if request.ProviderSessionCursor != wantCursor {
		t.Fatalf("ProviderSessionCursor = %q, want %q", request.ProviderSessionCursor, wantCursor)
	}
	if len(request.Messages) != len(wantContents) {
		t.Fatalf("request messages = %+v, want contents %q", request.Messages, wantContents)
	}
	for i, want := range wantContents {
		if request.Messages[i].Content != want {
			t.Fatalf("request message %d = %q, want %q", i, request.Messages[i].Content, want)
		}
	}
}

func TestStoppedProviderSessionKeepsPartialTextAndResumesWithOnlyNewMessage(t *testing.T) {
	sm, sess, fake, ag := newStoppedProviderSessionFixture(t)
	sess.AddUserMessage("first prompt")
	fake.stopEvents = []llm.StreamEvent{
		{Type: llm.StreamEventContentDelta, ContentDelta: "partial answer"},
		stoppedProviderSessionEvent("claude-session-1", true),
	}
	var runtimeEvents []Event
	err := runStoppedProviderTurn(t, ag, sess, fake, "first prompt", func(ev Event) {
		if ev.Type == EventLLMRuntime {
			runtimeEvents = append(runtimeEvents, ev)
		}
	})
	requireStoppedProviderSessionPaused(t, sess, err)
	for _, ev := range runtimeEvents {
		if ev.Runtime != nil && ev.Runtime.Type == llm.StreamEventProviderSession {
			t.Fatal("provider session event was forwarded to onEvent")
		}
	}

	last := sess.Messages[len(sess.Messages)-1]
	if last.Role != "assistant" || last.Content != "partial answer" {
		t.Fatalf("partial assistant message = %#v", last)
	}
	if got, _ := last.Metadata[messageMetadataProviderSessionCursor].(string); got != "claude-session-1" {
		t.Fatalf("partial message cursor = %q, want claude-session-1", got)
	}
	if got, _ := last.Metadata[messageMetadataProviderSessionIdentity].(string); got != stoppedProviderIdentity {
		t.Fatalf("partial message identity = %q, want %q", got, stoppedProviderIdentity)
	}

	reloaded, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if got, _ := reloaded.Metadata[metadataProviderSessionCursor].(string); got != "claude-session-1" {
		t.Fatalf("persisted session cursor = %q, want claude-session-1", got)
	}
	if got, _ := reloaded.Metadata[metadataProviderSessionIdentity].(string); got != stoppedProviderIdentity {
		t.Fatalf("persisted session identity = %q, want %q", got, stoppedProviderIdentity)
	}

	reloaded.AddUserMessage("second prompt")
	if err := runStoppedProviderTurn(t, ag, reloaded, fake, "second prompt", nil); err != nil {
		t.Fatalf("resumed run failed: %v", err)
	}
	if len(fake.requests) != 2 {
		t.Fatalf("captured requests = %d, want 2", len(fake.requests))
	}
	requireRequestContainsOnly(t, fake.requests[1], claudecli.BindProviderSessionCursor(stoppedProviderIdentity, "claude-session-1"), "second prompt")
}

func TestStoppedProviderSessionWithoutOutputMarksLastMessagePersistently(t *testing.T) {
	sm, sess, fake, ag := newStoppedProviderSessionFixture(t)
	sess.AddUserMessage("first prompt")
	fake.stopEvents = []llm.StreamEvent{stoppedProviderSessionEvent("claude-session-1", true)}
	requireStoppedProviderSessionPaused(t, sess, runStoppedProviderTurn(t, ag, sess, fake, "first prompt", nil))

	if len(sess.Messages) != 1 {
		t.Fatalf("messages after output-less stop = %d, want only the user message", len(sess.Messages))
	}
	reloaded, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if len(reloaded.Messages) != 1 || reloaded.Messages[0].Role != "user" {
		t.Fatalf("persisted messages = %+v, want only the user message", reloaded.Messages)
	}
	if got, _ := reloaded.Messages[0].Metadata[messageMetadataProviderSessionCursor].(string); got != "claude-session-1" {
		t.Fatalf("persisted user message cursor = %q, want claude-session-1", got)
	}
	if got, _ := reloaded.Messages[0].Metadata[messageMetadataProviderSessionIdentity].(string); got != stoppedProviderIdentity {
		t.Fatalf("persisted user message identity = %q, want %q", got, stoppedProviderIdentity)
	}

	reloaded.AddUserMessage("second prompt")
	if err := runStoppedProviderTurn(t, ag, reloaded, fake, "second prompt", nil); err != nil {
		t.Fatalf("resumed run failed: %v", err)
	}
	requireRequestContainsOnly(t, fake.requests[1], claudecli.BindProviderSessionCursor(stoppedProviderIdentity, "claude-session-1"), "second prompt")
}

func TestStoppedProviderSessionNotCaughtUpMarksNoMessage(t *testing.T) {
	sm, sess, fake, ag := newStoppedProviderSessionFixture(t)
	sess.AddUserMessage("first prompt")
	fake.stopEvents = []llm.StreamEvent{
		{Type: llm.StreamEventContentDelta, ContentDelta: "partial answer"},
		stoppedProviderSessionEvent("claude-session-1", false),
	}
	requireStoppedProviderSessionPaused(t, sess, runStoppedProviderTurn(t, ag, sess, fake, "first prompt", nil))

	if got, _ := sess.Metadata[metadataProviderSessionCursor].(string); got != "claude-session-1" {
		t.Fatalf("session cursor = %q, want claude-session-1", got)
	}
	for i, msg := range sess.Messages {
		if _, marked := msg.Metadata[messageMetadataProviderSessionCursor]; marked {
			t.Fatalf("message %d (%s) was marked although the CLI transcript is not caught up", i, msg.Role)
		}
	}

	reloaded, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	reloaded.AddUserMessage("second prompt")
	if err := runStoppedProviderTurn(t, ag, reloaded, fake, "second prompt", nil); err != nil {
		t.Fatalf("resumed run failed: %v", err)
	}
	requireRequestContainsOnly(t, fake.requests[1], claudecli.BindProviderSessionCursor(stoppedProviderIdentity, "claude-session-1"), "first prompt", "partial answer", "second prompt")
}

func TestStoppedProviderSessionWithoutSessionEventKeepsPreviousBehaviour(t *testing.T) {
	sm, sess, fake, ag := newStoppedProviderSessionFixture(t)
	sess.AddUserMessage("first prompt")
	fake.stopEvents = []llm.StreamEvent{{Type: llm.StreamEventContentDelta, ContentDelta: "partial answer"}}
	requireStoppedProviderSessionPaused(t, sess, runStoppedProviderTurn(t, ag, sess, fake, "first prompt", nil))

	if _, ok := sess.Metadata[metadataProviderSessionCursor]; ok {
		t.Fatal("session cursor saved without a provider session event")
	}
	if _, ok := sess.Metadata[metadataProviderSessionIdentity]; ok {
		t.Fatal("session identity saved without a provider session event")
	}
	for i, msg := range sess.Messages {
		if _, marked := msg.Metadata[messageMetadataProviderSessionCursor]; marked {
			t.Fatalf("message %d was marked without a provider session event", i)
		}
	}
	reloaded, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if last := reloaded.Messages[len(reloaded.Messages)-1]; last.Content != "partial answer" {
		t.Fatalf("partial answer not saved: %#v", last)
	}
}

func TestStoppedProviderSessionStillSendsSteeredMessage(t *testing.T) {
	sm, sess, fake, ag := newStoppedProviderSessionFixture(t)
	fake.stopEvents = []llm.StreamEvent{
		{Type: llm.StreamEventContentDelta, ContentDelta: "partial answer"},
		stoppedProviderSessionEvent("claude-session-1", true),
	}
	fake.beforeStop = func() {
		if _, err := sm.InjectUserMessage(sess.ID, "steered note", nil); err != nil {
			t.Error(err)
		}
	}
	sess.AddUserMessage("first prompt")
	if err := sm.Save(sess); err != nil {
		t.Fatal(err)
	}
	requireStoppedProviderSessionPaused(t, sess, runStoppedProviderTurn(t, ag, sess, fake, "first prompt", nil))
	reloaded, err := sm.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	reloaded.AddUserMessage("second prompt")
	if err := runStoppedProviderTurn(t, ag, reloaded, fake, "second prompt", nil); err != nil {
		t.Fatal(err)
	}
	requireRequestContainsOnly(t, fake.requests[1], claudecli.BindProviderSessionCursor(stoppedProviderIdentity, "claude-session-1"), "steered note", "second prompt")
}
