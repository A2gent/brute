package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateJobKeepsProvidedScheduleCron(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)

	body := `{"name":"Moved","schedule_text":"every day at 10:30","schedule_cron":"30 10 * * *","task_prompt":"do it","enabled":true}`
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs", strings.NewReader(body)))
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	var created JobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if created.ScheduleCron != "30 10 * * *" || created.ScheduleHuman != "every day at 10:30" {
		t.Fatalf("created schedule = %q / %q", created.ScheduleCron, created.ScheduleHuman)
	}

	bad := `{"name":"Moved","schedule_text":"x","schedule_cron":"not a cron","task_prompt":"do it"}`
	rec = httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs", strings.NewReader(bad)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cron status = %d, want 400", rec.Code)
	}
}

func TestUpdateJobKeepsProvidedScheduleCron(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	send := func(method, path, body string) (int, JobResponse) {
		t.Helper()
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var job JobResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &job)
		return rec.Code, job
	}
	_, created := send(http.MethodPost, "/jobs", `{"name":"Slots","schedule_text":"daily","schedule_cron":"0 5 * * *","task_prompt":"do it","enabled":true}`)

	const cron = "0 5 * * *;30 11 * * *"
	code, updated := send(http.MethodPut, "/jobs/"+created.ID, `{"schedule_text":"every day at 05:00, 11:30","schedule_cron":"`+cron+`"}`)
	if code != http.StatusOK || updated.ScheduleCron != cron || updated.ScheduleHuman != "every day at 05:00, 11:30" || updated.NextRunAt == nil {
		t.Fatalf("update status = %d, job = %+v", code, updated)
	}
	if !updated.Enabled || updated.Name != "Slots" {
		t.Fatalf("schedule update changed other fields: %+v", updated)
	}

	if code, _ := send(http.MethodPut, "/jobs/"+created.ID, `{"schedule_cron":"nope"}`); code != http.StatusBadRequest {
		t.Fatalf("invalid cron status = %d, want 400", code)
	}
}
