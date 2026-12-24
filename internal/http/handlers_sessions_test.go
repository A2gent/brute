package http

import (
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/storage"
)

func TestHandleListSessionsFiltersProjectAndMetadataKeys(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)

	projectID := "project-a"
	otherProjectID := "project-b"
	keepSession, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create keep session: %v", err)
	}
	keepSession.ProjectID = &projectID
	keepSession.Metadata = map[string]interface{}{
		"keep": "yes",
		"drop": "no",
	}
	if err := server.sessionManager.Save(keepSession); err != nil {
		t.Fatalf("save keep session: %v", err)
	}

	otherSession, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create other session: %v", err)
	}
	otherSession.ProjectID = &otherProjectID
	otherSession.Metadata = map[string]interface{}{"keep": "other"}
	if err := server.sessionManager.Save(otherSession); err != nil {
		t.Fatalf("save other session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/?include_metadata=true&project_id=project-a&metadata_keys=keep", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var items []SessionListItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected one filtered session, got %d: %#v", len(items), items)
	}
	if items[0].ID != keepSession.ID {
		t.Fatalf("expected session %q, got %q", keepSession.ID, items[0].ID)
	}
	if items[0].ProjectID != projectID {
		t.Fatalf("expected project %q, got %q", projectID, items[0].ProjectID)
	}
	if got := items[0].Metadata["keep"]; got != "yes" {
		t.Fatalf("expected kept metadata, got %#v", items[0].Metadata)
	}
	if _, ok := items[0].Metadata["drop"]; ok {
		t.Fatalf("expected drop metadata to be omitted, got %#v", items[0].Metadata)
	}
}

func TestHandleListSessionsIncludesSummary(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	sess.AddUserMessage("Investigate session summaries. Keep labels concise.")
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatalf("save session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var items []SessionListItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("expected at least one session")
	}
	if got, want := items[0].Summary, "Investigate session summaries."; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestHandleListSessionsSearchesDialogueContentOnly(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	projectID := "project-search"

	matchingUser, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create user match session: %v", err)
	}
	matchingUser.ProjectID = &projectID
	matchingUser.AddUserMessage("Please prepare the Release Notes today.")
	if err := server.sessionManager.Save(matchingUser); err != nil {
		t.Fatalf("save user match session: %v", err)
	}

	matchingAssistant, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create assistant match session: %v", err)
	}
	matchingAssistant.ProjectID = &projectID
	matchingAssistant.AddUserMessage("What changed?")
	matchingAssistant.AddAssistantMessage("The release notes are ready.", nil)
	if err := server.sessionManager.Save(matchingAssistant); err != nil {
		t.Fatalf("save assistant match session: %v", err)
	}

	toolOnly, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create tool-only session: %v", err)
	}
	toolOnly.ProjectID = &projectID
	toolOnly.AddUserMessage("Read the file.")
	toolOnly.AddAssistantMessage("", []session.ToolCall{{
		ID:    "tool-call-1",
		Name:  "read",
		Input: json.RawMessage(`{"path":"release notes.txt"}`),
	}})
	toolOnly.AddToolResult([]session.ToolResult{{
		ToolCallID: "tool-call-1",
		Name:       "read",
		Content:    "release notes from file contents",
	}})
	if err := server.sessionManager.Save(toolOnly); err != nil {
		t.Fatalf("save tool-only session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/?project_id=project-search&search=RELEASE+NOTES", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var items []SessionListItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	gotIDs := make(map[string]bool, len(items))
	for _, item := range items {
		gotIDs[item.ID] = true
	}
	if !gotIDs[matchingUser.ID] || !gotIDs[matchingAssistant.ID] {
		t.Fatalf("expected user and assistant matches, got %#v", gotIDs)
	}
	if gotIDs[toolOnly.ID] {
		t.Fatalf("expected tool calls and results to be excluded, got %#v", gotIDs)
	}
}

func TestHandleListSessionsSearchesTitleAndCyrillicCaseInsensitive(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	projectID := "project-search-unicode"

	titled, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create titled session: %v", err)
	}
	titled.ProjectID = &projectID
	titled.Title = "Миграция базы"
	titled.AddUserMessage("hello")
	if err := server.sessionManager.Save(titled); err != nil {
		t.Fatalf("save titled session: %v", err)
	}

	answered, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create answered session: %v", err)
	}
	answered.ProjectID = &projectID
	answered.AddUserMessage("что сделано?")
	answered.AddAssistantMessage("МИГРАЦИЯ завершена", nil)
	if err := server.sessionManager.Save(answered); err != nil {
		t.Fatalf("save answered session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/?project_id="+projectID+"&search="+url.QueryEscape("миграция"), nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var items []SessionListItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	gotIDs := make(map[string]bool, len(items))
	for _, item := range items {
		gotIDs[item.ID] = true
	}
	if !gotIDs[titled.ID] || !gotIDs[answered.ID] {
		t.Fatalf("expected title and cyrillic answer matches, got %#v", gotIDs)
	}
}

func TestHandleGetSessionFiltersMetadataKeys(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	sess.Metadata = map[string]interface{}{
		"keep": "yes",
		"drop": "no",
	}
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatalf("save session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/"+sess.ID+"?include_messages=false&include_metadata=true&metadata_keys=keep", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw session response: %v", err)
	}
	if _, ok := raw["active_runs"]; !ok {
		t.Fatalf("expected active_runs to be present even when zero, got %s", rec.Body.String())
	}
	var item SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
		t.Fatalf("decode session response: %v", err)
	}
	if got := item.Metadata["keep"]; got != "yes" {
		t.Fatalf("expected kept metadata, got %#v", item.Metadata)
	}
	if _, ok := item.Metadata["drop"]; ok {
		t.Fatalf("expected drop metadata to be omitted, got %#v", item.Metadata)
	}
	if len(item.Messages) != 0 {
		t.Fatalf("expected messages to be omitted, got %#v", item.Messages)
	}
}

func TestHandleDownloadSessionLogServesJSONLAttachment(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	logDir := t.TempDir()
	server.sessionManager.SetJSONLFolder(logDir)

	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	sess.AddUserMessage("download me")
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatalf("save session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/"+sess.ID+"/log", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/x-ndjson" {
		t.Fatalf("expected ndjson content type, got %q", got)
	}
	wantDisposition := `attachment; filename="session-` + sess.ID + `.jsonl"`
	if got := rec.Header().Get("Content-Disposition"); got != wantDisposition {
		t.Fatalf("expected disposition %q, got %q", wantDisposition, got)
	}
	if !strings.Contains(rec.Body.String(), `"event_type":"message"`) || !strings.Contains(rec.Body.String(), `"download me"`) {
		t.Fatalf("expected session log body, got %s", rec.Body.String())
	}
}

func TestHandleDownloadSessionLogRejectsMissingLog(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/missing/log", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDownloadSessionLogRejectsTraversalSessionID(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	server.sessionManager.SetJSONLFolder(t.TempDir())

	req := httptest.NewRequest(stdhttp.MethodGet, "/sessions/..%2Fsettings/log", nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusNotFound {
		t.Fatalf("expected 404 for unsafe session log path, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleGetSessionDoesNotExposeOrEraseCompressionState(t *testing.T) {
	server, _ := newBruteHTTPProxyTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatal(err)
	}
	sess.Metadata = map[string]interface{}{"custom": "keep"}
	original := strings.Repeat("x", 1<<20)
	if err := server.sessionManager.SaveCompressionEntries(sess.ID, []storage.CompressionEntry{{Hash: "content", Original: original}}); err != nil {
		t.Fatal(err)
	}
	sess.AddUserMessage("Keep this transcript")
	if err := server.sessionManager.Save(sess); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodGet, "/sessions/"+sess.ID, nil))
		if rec.Code != stdhttp.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var response SessionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if _, ok := response.Metadata["context_compression_store"]; ok {
			t.Fatal("internal compression state exposed")
		}
		if response.Metadata["custom"] != "keep" || len(response.Messages) != 1 || response.Messages[0].Content != "Keep this transcript" {
			t.Fatal("display lost session content")
		}
		if response.SystemPromptSnapshot == nil {
			t.Fatal("missing prompt snapshot")
		}
		stored, err := server.sessionManager.GetCompressionEntry(sess.ID, "content")
		if err != nil {
			t.Fatal(err)
		}
		if stored.Original != original {
			t.Fatal("snapshot save erased compression state")
		}
	}
}

func TestHandleUpdateSessionTitle(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	sess, err := server.sessionManager.Create("build")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	req := httptest.NewRequest(stdhttp.MethodPut, "/sessions/"+sess.ID+"/title", strings.NewReader(`{"title":"  Renamed  "}`))
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Title != "Renamed" {
		t.Fatalf("expected trimmed title, got %q", resp.Title)
	}
	saved, err := server.sessionManager.Get(sess.ID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if saved.Title != "Renamed" || saved.Summary != "Renamed" {
		t.Fatalf("expected persisted title and summary, got %q / %q", saved.Title, saved.Summary)
	}
}

func TestHandleUpdateSessionTitleRejectsMissingSession(t *testing.T) {
	t.Parallel()

	server, _ := newBruteHTTPProxyTestServer(t)
	req := httptest.NewRequest(stdhttp.MethodPut, "/sessions/missing/title", strings.NewReader(`{"title":"x"}`))
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)

	if rec.Code != stdhttp.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSessionListsIncludeJobTriggerType(t *testing.T) {
	t.Parallel()

	server, store := newBruteHTTPProxyTestServer(t)
	now := time.Now()
	want := map[string]string{}
	for jobID, triggerType := range map[string]string{
		"hook-job": jobTriggerWebhook, "loop-job": jobTriggerSchedule, "deleted-job": "", "": "",
	} {
		if triggerType != "" {
			job := &storage.RecurringJob{
				ID: jobID, Name: jobID, TaskPrompt: "run", TaskPromptSource: "text", Enabled: true,
				TriggerType: triggerType, CreatedAt: now, UpdatedAt: now,
			}
			if err := store.SaveJob(job); err != nil {
				t.Fatalf("save job %s: %v", jobID, err)
			}
		}
		for range 2 {
			sess, err := server.sessionManager.Create("build")
			if err != nil {
				t.Fatalf("create session: %v", err)
			}
			if jobID != "" {
				sess.JobID = &jobID
			}
			if err := server.sessionManager.Save(sess); err != nil {
				t.Fatalf("save session: %v", err)
			}
			want[sess.ID] = triggerType
		}
	}

	listRows := func(path string) []map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(stdhttp.MethodGet, path, nil))
		if rec.Code != stdhttp.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d: %s", path, rec.Code, rec.Body.String())
		}
		var rows []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return rows
	}
	assertRow := func(row map[string]any) {
		t.Helper()
		wantType := want[row["id"].(string)]
		got, present := row["job_trigger_type"]
		if present != (wantType != "") || (present && got != wantType) {
			t.Fatalf("job_trigger_type = %v (present=%v), want %q", got, present, wantType)
		}
	}

	rows := listRows("/sessions/")
	if len(rows) != len(want) {
		t.Fatalf("expected %d sessions, got %d", len(want), len(rows))
	}
	for _, row := range rows {
		assertRow(row)
	}

	jobRows := listRows("/jobs/hook-job/sessions")
	if len(jobRows) != 2 {
		t.Fatalf("expected 2 job sessions, got %d", len(jobRows))
	}
	for _, row := range jobRows {
		assertRow(row)
	}
}
