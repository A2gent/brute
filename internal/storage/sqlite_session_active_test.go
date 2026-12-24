package storage

import (
	"strings"
	"testing"
	"time"
)

func TestListActiveSessionsForDisplaySkipsArchivedRowsThroughIndex(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project, other := "selected", "other"
	now := time.Now()
	for i, row := range []*Session{
		{ID: "older", ProjectID: &project},
		{ID: "archived", ProjectID: &project, Metadata: SetSessionMetadataTime(nil, SessionArchivedAtKey, &now)},
		{ID: "newer", ProjectID: &project, Metadata: map[string]interface{}{"provider": "test"}},
		{ID: "broken", ProjectID: &project},
		{ID: "foreign", ProjectID: &other},
	} {
		row.AgentID, row.Status = "build", "completed"
		row.CreatedAt, row.UpdatedAt = now.Add(time.Duration(i)*time.Minute), now
		if err := store.SaveSession(row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`UPDATE sessions SET metadata = '{' WHERE id = 'broken'`); err != nil {
		t.Fatal(err)
	}

	for projectID, want := range map[string]string{project: "broken,newer,older", "": "foreign,broken,newer,older"} {
		rows, err := store.ListActiveSessionsForDisplay(projectID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		if got := strings.Join(ids, ","); got != want {
			t.Fatalf("project %q: active sessions = %s, want %s", projectID, got, want)
		}
	}

	var id, parent, unused int
	var plan string
	if err := store.db.QueryRow(`EXPLAIN QUERY PLAN SELECT metadata FROM sessions WHERE project_id = ? AND `+activeSessionSQL+` ORDER BY created_at DESC`, project).Scan(&id, &parent, &unused, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "idx_sessions_active_project_created") {
		t.Fatalf("active list does not use the partial index: %s", plan)
	}
}
