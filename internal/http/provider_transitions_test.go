package http

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/tools"
)

func TestProviderTransitionHTTPConsentAndIdempotency(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	sess.Metadata = map[string]interface{}{"provider": "lmstudio", "model": "source"}
	_ = s.sessionManager.Save(sess)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRecorder()
		s.router.ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
		return r
	}
	path := "/sessions/" + sess.ID + "/provider-transitions"
	body := `{"id":"test-transition","provider":"lmstudio","model":"target","mode":"confirm"}`
	for _, want := range []int{202, 200} {
		rec := call("POST", path, body)
		if rec.Code != want {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	tr := session.CurrentProviderTransition(fresh)
	if fresh.Metadata["provider"] != "lmstudio" || fresh.Metadata["model"] != "source" || tr.Confirmation != "pending" {
		t.Fatal("changed before consent")
	}
	rec := call("POST", path, strings.Replace(body, `"target"`, `"different"`, 1))
	if rec.Code != 409 {
		t.Fatalf("reused id %d", rec.Code)
	}
	decision := path + "/test-transition/decision"
	for i := 0; i < 2; i++ {
		rec = call("POST", decision, `{"decision":"reject"}`)
		if rec.Code != 200 {
			t.Fatalf("reject %d %s", rec.Code, rec.Body)
		}
	}
	if rec = call("POST", decision, `{"decision":"approve"}`); rec.Code != 409 {
		t.Fatal("reversed decision")
	}
	rec = call("GET", path, "")
	var out struct {
		Transitions []session.ProviderTransition `json:"transitions"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Transitions) != 1 || out.Transitions[0].Phase != "rejected" {
		t.Fatalf("durability %s", rec.Body)
	}
}
func TestProviderTransitionHTTPActiveRunAndChatGuard(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	_, release, err := s.sessionManager.AcquireRun(t.Context(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/"+sess.ID+"/provider-transitions", strings.NewReader(`{"id":"one","provider":"lmstudio","mode":"confirm"}`)))
	if rec.Code != 409 {
		t.Fatalf("active %d", rec.Code)
	}
	release()
	tr, _ := session.NewProviderTransition("one", session.ProviderEndpoint{}, session.ProviderEndpoint{Provider: "lmstudio"}, "manual", "confirm")
	session.PutProviderTransition(sess, tr)
	_ = s.sessionManager.Save(sess)
	rec = httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/"+sess.ID+"/chat", strings.NewReader(`{"message":"bypass"}`)))
	if rec.Code != 409 {
		t.Fatalf("chat bypass %d %s", rec.Code, rec.Body)
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	if len(fresh.Messages) != 0 {
		t.Fatal("guard mutated history")
	}
}

func TestRecoverInterruptedRunsPausesRunningSessions(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	sess.SetStatus(session.StatusRunning)
	_ = s.sessionManager.Save(sess)
	s.recoverInterruptedRuns(sess.UpdatedAt)
	fresh, _ := s.sessionManager.Get(sess.ID)
	if fresh.Status != session.StatusRunning {
		t.Fatalf("run started by this process was paused: %s", fresh.Status)
	}
	s.recoverInterruptedRuns(time.Now())
	fresh, _ = s.sessionManager.Get(sess.ID)
	if fresh.Status != session.StatusPaused {
		t.Fatalf("status %s", fresh.Status)
	}
}

func TestSecondProcessOnBusyPortKeepsLiveRuns(t *testing.T) {
	first, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := first.sessionManager.Create("test")
	sess.SetStatus(session.StatusRunning)
	_ = first.sessionManager.Save(sess)
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	second := NewServer(first.config, nil, tools.NewManager("."), session.NewManager(first.store), first.store, nil, listener.Addr().(*net.TCPAddr).Port)
	if err := second.Run(t.Context()); err == nil {
		t.Fatal("second server must fail to bind the busy port")
	}
	fresh, _ := first.sessionManager.Get(sess.ID)
	if fresh.Status != session.StatusRunning {
		t.Fatalf("live run was marked %s", fresh.Status)
	}
}

// An approved transition starts a run, so it must not leave the session "running"
// after that run stops (e.g. the target cannot be resolved).
func TestApprovedProviderTransitionDoesNotStayRunning(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	sess.Metadata = map[string]interface{}{"provider": "lmstudio", "model": "source"}
	_ = s.sessionManager.Save(sess)
	path := "/sessions/" + sess.ID + "/provider-transitions"
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(`{"id":"tr","provider":"lmstudio","model":"target","mode":"confirm"}`)))
	if rec.Code != 202 {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", path+"/tr/decision", strings.NewReader(`{"decision":"approve"}`)))
	if rec.Code != 200 {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.activeSessionRunCount(sess.ID) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	if fresh.Status == session.StatusRunning {
		t.Fatalf("status still running, transition %+v", session.CurrentProviderTransition(fresh))
	}
}
func TestPausedInterruptedTransitionIsSupersededByManualSwitch(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	sess.Metadata = map[string]interface{}{"provider": "lmstudio", "model": "stuck"}
	tr, _ := session.NewProviderTransition("stuck", session.ProviderEndpoint{Provider: "lmstudio", Model: "source"}, session.ProviderEndpoint{Provider: "lmstudio", Model: "stuck"}, "manual", "compact_auto")
	tr.Phase, tr.Error, tr.TargetOutcome = "paused", "continuation interrupted: quota reached", "failed"
	session.PutProviderTransition(sess, tr)
	_ = s.sessionManager.Save(sess)
	path := "/sessions/" + sess.ID + "/provider-transitions"
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", path+"/stuck/resume", nil))
	if rec.Code != 409 {
		t.Fatalf("interrupted continuation must not replay: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(`{"id":"next","provider":"lmstudio","model":"other","mode":"confirm"}`)))
	if rec.Code != 202 {
		t.Fatalf("switch from paused session %d %s", rec.Code, rec.Body)
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	ts := session.ProviderTransitions(fresh)
	if len(ts) != 2 || ts[0].Phase != "completed" || ts[0].TargetOutcome != "failed" || ts[0].Error == "" {
		t.Fatalf("paused transition not closed: %+v", ts)
	}
	if ts[1].Source.Model != "stuck" || ts[1].Confirmation != "pending" {
		t.Fatalf("new switch must start from the committed model: %+v", ts[1])
	}
}
func TestInvalidSwitchKeepsPausedTransition(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	tr, _ := session.NewProviderTransition("stuck", session.ProviderEndpoint{}, session.ProviderEndpoint{Provider: "lmstudio"}, "manual", "compact_auto")
	tr.Phase = "paused"
	session.PutProviderTransition(sess, tr)
	_ = s.sessionManager.Save(sess)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/"+sess.ID+"/provider-transitions", strings.NewReader(`{"id":"bad","provider":"lmstudio","mode":"nope"}`)))
	if rec.Code != 400 {
		t.Fatalf("invalid mode %d", rec.Code)
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	if got := session.CurrentProviderTransition(fresh); got.ID != "stuck" || got.Phase != "paused" {
		t.Fatalf("rejected request mutated the paused transition: %+v", got)
	}
}

func TestManualSwitchSkipsCompactionForSmallSession(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	window := s.resolveContextWindowForProvider("lmstudio", "target")
	if window <= 0 {
		t.Skip("no context window for test provider")
	}
	for _, tc := range []struct {
		name    string
		content string
		mode    string
	}{
		{"small", "hello", "switch_auto"},
		{"large", strings.Repeat("x", window*4), "confirm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, _ := s.sessionManager.Create("test")
			sess.Metadata = map[string]interface{}{"provider": "lmstudio", "model": "source"}
			sess.AddUserMessage(tc.content)
			_ = s.sessionManager.Save(sess)
			r := httptest.NewRecorder()
			s.router.ServeHTTP(r, httptest.NewRequest("PUT", "/sessions/"+sess.ID+"/provider", strings.NewReader(`{"provider":"lmstudio","model":"target","transition_id":"t-`+tc.name+`"}`)))
			var tr session.ProviderTransition
			_ = json.Unmarshal(r.Body.Bytes(), &tr)
			if r.Code != 202 || tr.Mode != tc.mode {
				t.Fatalf("%d mode=%s %s", r.Code, tr.Mode, r.Body)
			}
		})
	}
}

func TestTransitionContextFitsCapsAtSmallSessionSize(t *testing.T) {
	sess := &session.Session{}
	sess.AddUserMessage(strings.Repeat("x", 4*(smallSwitchContextTokens+1000)))
	if transitionContextFits(sess, 1_000_000) {
		t.Fatal("a session above the small-session cap must still compact on a large window")
	}
	small := &session.Session{}
	small.AddUserMessage(strings.Repeat("x", 4*(smallSwitchContextTokens-1000)))
	if !transitionContextFits(small, 1_000_000) {
		t.Fatal("a session under the cap must switch verbatim")
	}
}

func TestUpdateSessionReasoningEffortKeepsModelAndHistory(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	sess.Metadata = map[string]interface{}{"provider": "lmstudio", "model": "source"}
	_ = s.sessionManager.Save(sess)
	put := func(body string) int {
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, httptest.NewRequest("PUT", "/sessions/"+sess.ID+"/reasoning-effort", strings.NewReader(body)))
		return rec.Code
	}
	for _, effort := range []string{"high", ""} {
		if code := put(`{"reasoning_effort":"` + effort + `"}`); code != 200 {
			t.Fatalf("effort %q: %d", effort, code)
		}
		fresh, _ := s.sessionManager.Get(sess.ID)
		if sessionReasoningEffort(fresh) != effort || fresh.Metadata["model"] != "source" || session.CurrentProviderTransition(fresh) != nil {
			t.Fatalf("effort %q: %v", effort, fresh.Metadata)
		}
	}
	if code := put(`{}`); code != 400 {
		t.Fatalf("missing effort: %d", code)
	}
	_, release, err := s.sessionManager.AcquireRun(t.Context(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if code := put(`{"reasoning_effort":"high"}`); code != 409 {
		t.Fatalf("active run: %d", code)
	}
}

func TestProviderSwitchStoresReasoningEffort(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess, _ := s.sessionManager.Create("test")
	sess.Metadata = map[string]interface{}{"provider": "lmstudio", "model": "source", "reasoning_effort": "low"}
	_ = s.sessionManager.Save(sess)
	for _, tc := range []struct {
		effort string
		want   int
	}{{"High", 202}, {"high", 200}, {"max", 409}} {
		rec := httptest.NewRecorder()
		body := `{"provider":"lmstudio","model":"target","mode":"confirm","transition_id":"t","reasoning_effort":"` + tc.effort + `"}`
		s.router.ServeHTTP(rec, httptest.NewRequest("PUT", "/sessions/"+sess.ID+"/provider", strings.NewReader(body)))
		if rec.Code != tc.want {
			t.Fatalf("%s: %d %s", tc.effort, rec.Code, rec.Body)
		}
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	if effort := session.CurrentProviderTransition(fresh).TargetEffort; effort == nil || *effort != "high" || sessionReasoningEffort(fresh) != "low" {
		t.Fatalf("target effort %v, session effort %q", effort, sessionReasoningEffort(fresh))
	}
}

func queuedTransitionSession(t *testing.T, s *Server, paused bool, prompt string) *session.Session {
	t.Helper()
	sess, err := s.sessionManager.CreateQueued("build")
	if err != nil {
		t.Fatal(err)
	}
	sess.Metadata = map[string]interface{}{
		"provider": "lmstudio", "model": "source", "routed_provider": "lmstudio", "routed_model": "routed",
		sessionQueueModeMetadataKey: sessionQueueModeSerial, sessionQueueAutoStartKey: true,
	}
	setSessionQueuePaused(sess, paused)
	sess.AddUserMessage(prompt)
	if err := s.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func putSessionProvider(s *Server, id, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("PUT", "/sessions/"+id+"/provider", strings.NewReader(body)))
	return rec
}

func TestQueuedSessionProviderSwitchRequiresPause(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess := queuedTransitionSession(t, s, false, "task")
	rec := putSessionProvider(s, sess.ID, `{"provider":"lmstudio","model":"target","transition_id":"t"}`)
	if rec.Code != 409 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	fresh, _ := s.sessionManager.Get(sess.ID)
	if fresh.Metadata["model"] != "source" || session.CurrentProviderTransition(fresh) != nil {
		t.Fatalf("rejected switch changed the session: %v", fresh.Metadata)
	}
}

func TestPausedQueuedSessionProviderSwitchAppliesWithoutStarting(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	sess := queuedTransitionSession(t, s, true, "task")
	body := `{"provider":"lmstudio","model":"target","transition_id":"t","reasoning_effort":"High"}`
	for range 2 {
		if rec := putSessionProvider(s, sess.ID, body); rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if rec := putSessionProvider(s, sess.ID, `{"provider":"lmstudio","model":"second","transition_id":"t2"}`); rec.Code != 200 {
		t.Fatalf("second switch: %d %s", rec.Code, rec.Body)
	}
	s.recoverProviderTransitions()
	fresh, _ := s.sessionManager.Get(sess.ID)
	if fresh.Status != session.StatusQueued || !sessionIsQueuePaused(fresh) || !sessionIsSerialQueuedAutoRun(fresh) || s.activeSessionRunCount(sess.ID) != 0 {
		t.Fatalf("switch started or unqueued the session: %s %v", fresh.Status, fresh.Metadata)
	}
	ts := session.ProviderTransitions(fresh)
	if len(ts) != 2 || !ts[0].Terminal() || !ts[1].Terminal() || ts[1].Source.Model != "target" {
		t.Fatalf("transitions: %+v", ts)
	}
	routed, _ := sessionRoutedProviderAndModel(fresh)
	if fresh.Metadata["model"] != "second" || sessionReasoningEffort(fresh) != "high" || routed != "" || len(fresh.Messages) != 1 {
		t.Fatalf("target not committed: %v", fresh.Metadata)
	}
}

func TestPausedQueuedSessionRejectsUnsafeSwitch(t *testing.T) {
	s, _ := newBruteHTTPProxyTestServer(t)
	window := s.resolveContextWindowForProvider("lmstudio", "target")
	if window <= 0 {
		t.Fatal("no context window for test provider")
	}
	for _, tc := range []struct{ name, prompt, body string }{
		{"history", strings.Repeat("x", window*4), `{"provider":"lmstudio","model":"target"}`},
		{"mode", "task", `{"provider":"lmstudio","model":"target","mode":"compact_auto"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := queuedTransitionSession(t, s, true, tc.prompt)
			if rec := putSessionProvider(s, sess.ID, tc.body); rec.Code != 409 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			fresh, _ := s.sessionManager.Get(sess.ID)
			if fresh.Metadata["model"] != "source" || !sessionIsQueuePaused(fresh) {
				t.Fatalf("rejected switch changed the session: %v", fresh.Metadata)
			}
		})
	}
}

func TestResumedQueuedSessionRunsOnSwitchedModel(t *testing.T) {
	models := make(chan string, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(raw, &req) == nil && req.Model != "" {
			select {
			case models <- req.Model:
			default:
			}
		}
		http.Error(w, `{"error":"stop"}`, http.StatusBadRequest)
	}))
	defer upstream.Close()
	s, _ := newBruteHTTPProxyTestServer(t)
	provider := s.config.Providers[string(config.ProviderLMStudio)]
	provider.BaseURL = upstream.URL + "/v1"
	s.config.SetProvider(config.ProviderLMStudio, provider)
	sess := queuedTransitionSession(t, s, true, "task")
	if rec := putSessionProvider(s, sess.ID, `{"provider":"lmstudio","model":"target"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, httptest.NewRequest("POST", "/sessions/"+sess.ID+"/start", nil))
	if rec.Code != 200 {
		t.Fatalf("start %d %s", rec.Code, rec.Body)
	}
	select {
	case got := <-models:
		if got != "target" {
			t.Fatalf("resumed on %q, want target", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("resumed session made no model request")
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.activeSessionRunCount(sess.ID) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}
