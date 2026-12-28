package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
	"github.com/go-chi/chi/v5"
)

func TestArchiveNeverStartedQueuedSessionTransitionsToDismissed(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)

	neverStarted, err := sm.CreateQueued("build")
	if err != nil {
		t.Fatalf("create queued: %v", err)
	}
	neverStarted.AddUserMessage("suggested follow-up")
	if err := sm.Save(neverStarted); err != nil {
		t.Fatalf("save queued: %v", err)
	}

	startedQueued, err := sm.CreateQueued("build")
	if err != nil {
		t.Fatalf("create started queued: %v", err)
	}
	startedQueued.AddUserMessage("first prompt")
	startedQueued.AddAssistantMessage("first reply", nil)
	startedQueued.AddUserMessage("queued follow-up")
	if err := sm.Save(startedQueued); err != nil {
		t.Fatalf("save started queued: %v", err)
	}

	if rec := callSessionArchiveHandler(t, server.handleArchiveSession, neverStarted.ID); rec.Code != http.StatusOK {
		t.Fatalf("archive neverStarted status = %d, body = %s", rec.Code, rec.Body.String())
	}
	updatedNeverStarted, err := sm.Get(neverStarted.ID)
	if err != nil {
		t.Fatalf("get neverStarted: %v", err)
	}
	if updatedNeverStarted.Status != session.StatusDismissed {
		t.Fatalf("archived never-started status = %s, want %s", updatedNeverStarted.Status, session.StatusDismissed)
	}
	if sessionArchivedAt(updatedNeverStarted) == nil {
		t.Fatalf("expected archived_at set on dismissed session")
	}
	if stuck := listSessionIDs(t, server, "?archived=queued"); len(stuck) != 0 {
		t.Fatalf("dismissed session must not appear in archived=queued, got %#v", stuck)
	}

	if rec := callSessionArchiveHandler(t, server.handleArchiveSession, startedQueued.ID); rec.Code != http.StatusOK {
		t.Fatalf("archive startedQueued status = %d, body = %s", rec.Code, rec.Body.String())
	}
	updatedStarted, err := sm.Get(startedQueued.ID)
	if err != nil {
		t.Fatalf("get startedQueued: %v", err)
	}
	if updatedStarted.Status == session.StatusDismissed {
		t.Fatalf("started session must not become dismissed on archive")
	}

	if rec := callSessionArchiveHandler(t, server.handleUnarchiveSession, neverStarted.ID); rec.Code != http.StatusOK {
		t.Fatalf("unarchive dismissed status = %d, body = %s", rec.Code, rec.Body.String())
	}
	restored, err := sm.Get(neverStarted.ID)
	if err != nil {
		t.Fatalf("get restored: %v", err)
	}
	if restored.Status != session.StatusQueued {
		t.Fatalf("restored dismissed status = %s, want %s", restored.Status, session.StatusQueued)
	}
	if sessionArchivedAt(restored) != nil {
		t.Fatalf("expected archived_at cleared on restore")
	}
}

func TestBulkQueueStartAndDismissEndpoints(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)

	q1, _ := sm.CreateQueued("build")
	q1.AddUserMessage("task 1")
	_ = sm.Save(q1)

	q2, _ := sm.CreateQueued("build")
	q2.AddUserMessage("task 2")
	_ = sm.Save(q2)

	qStarted, _ := sm.CreateQueued("build")
	qStarted.AddUserMessage("task 3")
	qStarted.AddAssistantMessage("reply 3", nil)
	_ = sm.Save(qStarted)

	done, _ := sm.Create("build")
	done.SetStatus(session.StatusCompleted)
	_ = sm.Save(done)

	dismissBody, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{q1.ID, qStarted.ID, done.ID, "missing"}})
	dismissReq := httptest.NewRequest(http.MethodPost, "/sessions/queue/dismiss", bytes.NewReader(dismissBody))
	dismissRec := httptest.NewRecorder()
	server.handleDismissQueuedSessions(dismissRec, dismissReq)
	if dismissRec.Code != http.StatusOK {
		t.Fatalf("dismiss status = %d, body = %s", dismissRec.Code, dismissRec.Body.String())
	}
	var dismissResp QueueSessionsMutationResponse
	if err := json.NewDecoder(dismissRec.Body).Decode(&dismissResp); err != nil {
		t.Fatalf("decode dismiss response: %v", err)
	}
	if len(dismissResp.Updated) != 1 || dismissResp.Updated[0] != q1.ID {
		t.Fatalf("dismiss updated = %#v, want [%s]", dismissResp.Updated, q1.ID)
	}
	if len(dismissResp.Skipped) != 3 {
		t.Fatalf("dismiss skipped = %#v, want 3 skipped", dismissResp.Skipped)
	}
	reloadedQ1, err := sm.Get(q1.ID)
	if err != nil {
		t.Fatalf("dismiss must not delete session: %v", err)
	}
	if reloadedQ1.Status != session.StatusDismissed || sessionArchivedAt(reloadedQ1) == nil {
		t.Fatalf("q1 status=%s archived=%v, want dismissed + archived", reloadedQ1.Status, sessionArchivedAt(reloadedQ1))
	}

	startBody, _ := json.Marshal(QueueSessionsRequest{SessionIDs: []string{q2.ID, q1.ID, done.ID}})
	startReq := httptest.NewRequest(http.MethodPost, "/sessions/queue/start", bytes.NewReader(startBody))
	startRec := httptest.NewRecorder()
	server.handleStartQueuedSessions(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", startRec.Code, startRec.Body.String())
	}
	var startResp QueueSessionsMutationResponse
	if err := json.NewDecoder(startRec.Body).Decode(&startResp); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if len(startResp.Updated) != 1 || startResp.Updated[0] != q2.ID {
		t.Fatalf("start updated = %#v, want [%s]", startResp.Updated, q2.ID)
	}
	reloadedQ2, _ := sm.Get(q2.ID)
	if reloadedQ2.Status != session.StatusRunning {
		t.Fatalf("q2 status = %s, want running", reloadedQ2.Status)
	}
}

func TestSuggestSessionOpenLimitPerParentAndDismiss(t *testing.T) {
	server, sm := newSessionArchiveTestServer(t)
	server.registerServerBackedTools(server.toolManager)

	parent, err := sm.Create("build")
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	ctx := context.WithValue(context.Background(), "session_id", parent.ID)

	tool, ok := server.toolManager.Get("suggest_session")
	if !ok {
		t.Fatalf("suggest_session tool not registered")
	}

	invalid, err := tool.Execute(ctx, json.RawMessage(`{"title":"Invalid","prompt":"Fix it","agent_id":"not-an-agent"}`))
	if err != nil || invalid.Success || !strings.Contains(invalid.Error, "not-an-agent") || !strings.Contains(invalid.Error, "list_agents") {
		t.Fatalf("expected retry guidance, got %v %+v", err, invalid)
	}
	builtin, err := tool.Execute(ctx, json.RawMessage(`{"title":"Done","prompt":"Already handled","agent_id":"builtin:host-agent","completed":true}`))
	if err != nil || !builtin.Success {
		t.Fatalf("builtin rejected: %v %+v", err, builtin)
	}

	var firstCardKey string
	for i := 1; i <= 5; i++ {
		raw, _ := json.Marshal(map[string]interface{}{
			"title":  fmt.Sprintf("Suggestion %d", i),
			"prompt": fmt.Sprintf("Do suggestion %d", i),
		})
		res, err := tool.Execute(ctx, raw)
		if err != nil || !res.Success {
			t.Fatalf("suggestion %d failed: err=%v res=%#v", i, err, res)
		}
		if i == 1 {
			firstCardKey, _ = res.Metadata["card_key"].(string)
		}
	}

	sixthRaw, _ := json.Marshal(map[string]interface{}{
		"title":  "Suggestion 6",
		"prompt": "Do suggestion 6",
	})
	sixthRes, err := tool.Execute(ctx, sixthRaw)
	if err != nil {
		t.Fatalf("sixth suggestion error: %v", err)
	}
	if sixthRes.Success {
		t.Fatalf("expected 6th suggestion to hit default limit 5")
	}
	if !strings.Contains(sixthRes.Error, "5/5") || !strings.Contains(sixthRes.Error, "Combine") || !strings.Contains(sixthRes.Error, "prioritize") {
		t.Fatalf("unexpected limit error: %q", sixthRes.Error)
	}

	queuedChild, _ := sm.CreateQueued("build")
	queuedChild.ParentID = &parent.ID
	queuedChild.AddUserMessage("Do suggestion 1")
	queuedChild.Metadata[tools.SessionActionCardKeyMetadataKey] = firstCardKey
	queuedChild.Metadata["source"] = tools.SessionActionCardSource
	_ = sm.Save(queuedChild)

	dismissPayload, _ := json.Marshal(DismissSessionSuggestionsRequest{CardKeys: []string{firstCardKey}})
	dismissReq := httptest.NewRequest(http.MethodPost, "/sessions/"+parent.ID+"/suggestions/dismiss", bytes.NewReader(dismissPayload))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("sessionID", parent.ID)
	dismissReq = dismissReq.WithContext(context.WithValue(dismissReq.Context(), chi.RouteCtxKey, rctx))
	dismissRec := httptest.NewRecorder()
	server.handleDismissSessionSuggestions(dismissRec, dismissReq)
	if dismissRec.Code != http.StatusOK {
		t.Fatalf("dismiss suggestions status = %d, body = %s", dismissRec.Code, dismissRec.Body.String())
	}
	var dismissResp DismissSessionSuggestionsResponse
	if err := json.NewDecoder(dismissRec.Body).Decode(&dismissResp); err != nil {
		t.Fatalf("decode dismiss suggestions: %v", err)
	}
	if len(dismissResp.DismissedSessionIDs) != 1 || dismissResp.DismissedSessionIDs[0] != queuedChild.ID {
		t.Fatalf("dismissed_session_ids = %#v, want [%s]", dismissResp.DismissedSessionIDs, queuedChild.ID)
	}
	reloadedChild, _ := sm.Get(queuedChild.ID)
	if reloadedChild.Status != session.StatusDismissed {
		t.Fatalf("linked queued child status = %s, want dismissed", reloadedChild.Status)
	}

	retrySixth, err := tool.Execute(ctx, sixthRaw)
	if err != nil || !retrySixth.Success {
		t.Fatalf("after dismissing one suggestion, 6th should succeed: err=%v res=%#v", err, retrySixth)
	}

	if err := server.store.SaveSettings(map[string]string{maxOpenSuggestionsSettingKey: "2"}); err != nil {
		t.Fatalf("save custom limit: %v", err)
	}
	seventhRaw, _ := json.Marshal(map[string]interface{}{
		"title":  "Suggestion 7",
		"prompt": "Do suggestion 7",
	})
	seventhRes, err := tool.Execute(ctx, seventhRaw)
	if err != nil || seventhRes.Success || !strings.Contains(seventhRes.Error, "5/2") {
		t.Fatalf("expected custom limit 2 rejection, got err=%v res=%#v", err, seventhRes)
	}

	if err := server.store.SaveSettings(map[string]string{maxOpenSuggestionsSettingKey: "0"}); err != nil {
		t.Fatalf("save unlimited setting: %v", err)
	}
	unlimitedRes, err := tool.Execute(ctx, seventhRaw)
	if err != nil || !unlimitedRes.Success {
		t.Fatalf("expected 0 to disable limit, got err=%v res=%#v", err, unlimitedRes)
	}
}

func TestSettingsMaxOpenSuggestionsDefaultAndValidation(t *testing.T) {
	server, _ := newSessionArchiveTestServer(t)

	getReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	getRec := httptest.NewRecorder()
	server.handleGetSettings(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get settings status = %d", getRec.Code)
	}
	var settingsResp SettingsResponse
	if err := json.NewDecoder(getRec.Body).Decode(&settingsResp); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if settingsResp.Settings[maxOpenSuggestionsSettingKey] != "5" {
		t.Fatalf("default %s = %q, want 5", maxOpenSuggestionsSettingKey, settingsResp.Settings[maxOpenSuggestionsSettingKey])
	}

	badBody, _ := json.Marshal(UpdateSettingsRequest{
		Settings: map[string]string{maxOpenSuggestionsSettingKey: "-1"},
		Merge:    true,
	})
	badReq := httptest.NewRequest(http.MethodPut, "/settings", bytes.NewReader(badBody))
	badRec := httptest.NewRecorder()
	server.handleUpdateSettings(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("negative limit status = %d, want 400", badRec.Code)
	}

	okBody, _ := json.Marshal(UpdateSettingsRequest{
		Settings: map[string]string{maxOpenSuggestionsSettingKey: "3"},
		Merge:    true,
	})
	okReq := httptest.NewRequest(http.MethodPut, "/settings", bytes.NewReader(okBody))
	okRec := httptest.NewRecorder()
	server.handleUpdateSettings(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid limit status = %d, body = %s", okRec.Code, okRec.Body.String())
	}
	saved, _ := server.store.GetSettings()
	if saved[maxOpenSuggestionsSettingKey] != "3" {
		t.Fatalf("saved %s = %q, want 3", maxOpenSuggestionsSettingKey, saved[maxOpenSuggestionsSettingKey])
	}
	_ = storage.SessionArchivedAtKey
}
