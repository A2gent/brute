package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/storage"
)

func TestProjectLoopTickEndpoints(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	now := time.Now().UTC()
	for _, id := range []string{"p1", "p2"} {
		if err := store.SaveProject(&storage.Project{ID: id, Name: id, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("SaveProject(%s): %v", id, err)
		}
	}

	send := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	createJob := func(body string) JobResponse {
		t.Helper()
		rec := send(http.MethodPost, "/jobs", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /jobs = %d: %s", rec.Code, rec.Body.String())
		}
		var out JobResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode job: %v", err)
		}
		return out
	}

	daily := createJob(`{"name":"Daily","project_id":"p1","schedule_text":"every day at 11:30","schedule_cron":"30 11 * * *","task_prompt":"run","enabled":true}`)
	weekly := createJob(`{"name":"Weekly","project_id":"p1","schedule_text":"every Sunday at 01:30","schedule_cron":"30 1 * * 0","task_prompt":"run","enabled":true}`)
	fast := createJob(`{"name":"Fast","project_id":"p1","schedule_text":"every 15 minutes","schedule_cron":"*/15 * * * *","task_prompt":"run","enabled":true}`)
	hook := createJob(`{"name":"Hook","project_id":"p1","trigger_type":"webhook","trigger_source":"agent","task_prompt":"run","enabled":true}`)
	other := createJob(`{"name":"Other","project_id":"p2","schedule_text":"every day at 09:00","schedule_cron":"0 9 * * *","task_prompt":"run","enabled":true}`)

	getRec := send(http.MethodGet, "/projects/p1/loops/tick", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET tick = %d: %s", getRec.Code, getRec.Body.String())
	}
	var initialTick ProjectLoopTickResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &initialTick); err != nil {
		t.Fatal(err)
	}
	if initialTick.TickMinutes != 60 || initialTick.ScaleFactor != 1 || initialTick.MinTickMinutes != 5 {
		t.Fatalf("initialTick = %+v", initialTick)
	}

	for name, body := range map[string]string{
		"below min": `{"tick_minutes":4}`,
		"zero":      `{"tick_minutes":0}`,
		"above max": `{"tick_minutes":1441}`,
		"bad json":  `{`,
	} {
		if rec := send(http.MethodPut, "/projects/p1/loops/tick", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := send(http.MethodPut, "/projects/missing/loops/tick", `{"tick_minutes":15}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing project: status = %d", rec.Code)
	}

	put15 := send(http.MethodPut, "/projects/p1/loops/tick", `{"tick_minutes":15}`)
	if put15.Code != http.StatusOK {
		t.Fatalf("PUT 15 = %d: %s", put15.Code, put15.Body.String())
	}
	var resp15 ProjectLoopTickUpdateResponse
	if err := json.Unmarshal(put15.Body.Bytes(), &resp15); err != nil {
		t.Fatal(err)
	}
	if resp15.TickMinutes != 15 || resp15.ScaleFactor != 4 || resp15.UpdatedCount != 3 || resp15.SkippedCount != 0 {
		t.Fatalf("resp15 = %+v", resp15)
	}

	byID := func(id string) *storage.RecurringJob {
		t.Helper()
		j, err := store.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	if got := byID(daily.ID).ScheduleCron; got != "30 5,11,17,23 * * *" {
		t.Fatalf("daily at 15m = %q", got)
	}
	if got := byID(fast.ID).ScheduleCron; got != "*/5 * * * *" {
		t.Fatalf("fast at 15m = %q, want 5m floor */5 * * * *", got)
	}
	if got := byID(hook.ID).ScheduleCron; got != "" {
		t.Fatalf("hook should keep empty cron, got %q", got)
	}
	if got := byID(other.ID).ScheduleCron; got != "0 9 * * *" {
		t.Fatalf("other project job should be untouched, got %q", got)
	}

	if rec := send(http.MethodPut, "/projects/p1", `{"name":"Renamed","settings":{"foo":"bar"}}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT project = %d: %s", rec.Code, rec.Body.String())
	}
	getAfterRename := send(http.MethodGet, "/projects/p1/loops/tick", "")
	var tickAfterRename ProjectLoopTickResponse
	if err := json.Unmarshal(getAfterRename.Body.Bytes(), &tickAfterRename); err != nil {
		t.Fatal(err)
	}
	if tickAfterRename.TickMinutes != 15 {
		t.Fatalf("tick lost after project settings update: %+v", tickAfterRename)
	}

	put60 := send(http.MethodPut, "/projects/p1/loops/tick", `{"tick_minutes":60}`)
	if put60.Code != http.StatusOK {
		t.Fatalf("PUT 60 = %d: %s", put60.Code, put60.Body.String())
	}
	if got := byID(daily.ID); got.ScheduleCron != "30 11 * * *" || got.ScheduleHuman != "every day at 11:30" {
		t.Fatalf("daily round-trip = (%q, %q)", got.ScheduleCron, got.ScheduleHuman)
	}
	if got := byID(weekly.ID); got.ScheduleCron != "30 1 * * 0" || got.ScheduleHuman != "every Sunday at 01:30" {
		t.Fatalf("weekly round-trip = (%q, %q)", got.ScheduleCron, got.ScheduleHuman)
	}
	if got := byID(fast.ID); got.ScheduleCron != "*/15 * * * *" {
		t.Fatalf("fast round-trip = %q", got.ScheduleCron)
	}

	send(http.MethodPut, "/projects/p1/loops/tick", `{"tick_minutes":15}`)
	if rec := send(http.MethodPut, "/jobs/"+daily.ID, `{"schedule_text":"every 2 hours","schedule_cron":"0 */2 * * *"}`); rec.Code != http.StatusOK {
		t.Fatalf("manual edit = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := send(http.MethodPut, "/projects/p1/loops/tick", `{"tick_minutes":30}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 30 = %d: %s", rec.Code, rec.Body.String())
	}
	if got := byID(daily.ID).ScheduleCron; got != "0 */4 * * *" {
		t.Fatalf("manually edited job scaled 15->30 = %q, want 0 */4 * * *", got)
	}
}
