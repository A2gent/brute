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

func TestSaveJobOrderEndpoint(t *testing.T) {
	server, store := newUnifiedAgentsTestServer(t)
	now := time.Now().UTC()
	for _, id := range []string{"p1", "p2"} {
		if err := store.SaveProject(&storage.Project{ID: id, Name: id, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("SaveProject: %v", err)
		}
	}
	send := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	create := func(name, projectID string) string {
		t.Helper()
		rec := send(http.MethodPost, "/jobs", `{"name":"`+name+`","project_id":"`+projectID+`","schedule_text":"daily","schedule_cron":"0 5 * * *","task_prompt":"do it","enabled":true}`)
		var job JobResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil || job.ID == "" {
			t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
		}
		return job.ID
	}
	first, second, foreign := create("first", "p1"), create("second", "p1"), create("foreign", "p2")

	if rec := send(http.MethodPut, "/jobs/order", `{"project_id":"p1","job_ids":["`+first+`","`+second+`"]}`); rec.Code != http.StatusNoContent {
		t.Fatalf("order status = %d: %s", rec.Code, rec.Body.String())
	}
	var listed []JobResponse
	if err := json.Unmarshal(send(http.MethodGet, "/jobs?project_id=p1", "").Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].ID != first || listed[0].Position != 1 || listed[1].ID != second || listed[1].Position != 2 {
		t.Fatalf("listed = %+v", listed)
	}

	for name, body := range map[string]string{
		"malformed":       `{`,
		"missing ids":     `{"project_id":"p1"}`,
		"empty ids":       `{"project_id":"p1","job_ids":[]}`,
		"unknown project": `{"project_id":"nope","job_ids":["` + first + `"]}`,
		"unknown id":      `{"project_id":"p1","job_ids":["nope"]}`,
		"foreign id":      `{"project_id":"p1","job_ids":["` + foreign + `"]}`,
		"duplicate id":    `{"project_id":"p1","job_ids":["` + first + `","` + first + `"]}`,
	} {
		if rec := send(http.MethodPut, "/jobs/order", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d: %s", name, rec.Code, rec.Body.String())
		}
	}

	if rec := send(http.MethodPut, "/jobs/"+first, `{"name":"renamed"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"position":1`) {
		t.Fatalf("update status = %d: %s", rec.Code, rec.Body.String())
	}
}
