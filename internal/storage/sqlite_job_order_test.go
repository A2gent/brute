package storage

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func newOrderTestJob(id, projectID string, minute int) *RecurringJob {
	at := time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)
	last, next := at.Add(time.Minute), at.Add(time.Hour)
	job := &RecurringJob{ID: id, Name: id, ScheduleHuman: "hourly", ScheduleCron: "0 * * * *", TaskPrompt: "do",
		Enabled: true, LastRunAt: &last, NextRunAt: &next, CreatedAt: at, UpdatedAt: at}
	if projectID != "" {
		job.ProjectID = &projectID
	}
	return job
}

func seedOrderStore(t *testing.T, dir string) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(dir)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	for minute, seed := range [][2]string{{"a", "p1"}, {"b", "p1"}, {"c", "p1"}, {"x", "p2"}, {"n", ""}} {
		if err := store.SaveJob(newOrderTestJob(seed[0], seed[1], minute)); err != nil {
			t.Fatalf("SaveJob: %v", err)
		}
	}
	return store
}

func listedProjectOrder(t *testing.T, store *SQLiteStore, projectID string) string {
	t.Helper()
	jobs, err := store.ListJobs()
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	var ids []string
	for _, job := range jobs {
		if (job.ProjectID == nil && projectID == "") || (job.ProjectID != nil && *job.ProjectID == projectID) {
			ids = append(ids, job.ID)
		}
	}
	return strings.Join(ids, ",")
}

func TestSaveJobOrderPersistsAndKeepsScheduleFields(t *testing.T) {
	dir := t.TempDir()
	store := seedOrderStore(t, dir)
	before, err := store.GetJob("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobOrder("p1", []string{"b", "a", "c"}); err != nil {
		t.Fatalf("SaveJobOrder: %v", err)
	}
	if err := store.SaveJob(newOrderTestJob("new", "p1", 30)); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if got := listedProjectOrder(t, store, "p1"); got != "b,a,c,new" {
		t.Fatalf("order = %s", got)
	}
	after, err := store.GetJob("a")
	if err != nil {
		t.Fatal(err)
	}
	if after.ScheduleCron != before.ScheduleCron || after.ScheduleHuman != before.ScheduleHuman || after.Enabled != before.Enabled ||
		!after.NextRunAt.Equal(*before.NextRunAt) || !after.LastRunAt.Equal(*before.LastRunAt) || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("ordering changed other fields: %+v vs %+v", after, before)
	}
}

func TestSaveJobKeepsOrderUnlessProjectChanges(t *testing.T) {
	store := seedOrderStore(t, t.TempDir())
	defer store.Close()
	stale, err := store.GetJob("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobOrder("p1", []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobOrder("", []string{"n"}); err != nil {
		t.Fatal(err)
	}
	stale.Name = "renamed"
	if err := store.SaveJob(stale); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetJob("a"); got.Position != 1 || got.Name != "renamed" {
		t.Fatalf("stale save: position=%d name=%s", got.Position, got.Name)
	}
	other := "p2"
	stale.ProjectID = &other
	if err := store.SaveJob(stale); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetJob("a"); got.Position != 0 {
		t.Fatalf("moved job position = %d", got.Position)
	}
	if got, _ := store.GetJob("n"); got.Position != 1 {
		t.Fatalf("job without project position = %d", got.Position)
	}
}

func TestSaveJobOrderRollsBackInvalidIDs(t *testing.T) {
	store := seedOrderStore(t, t.TempDir())
	defer store.Close()
	if err := store.SaveJobOrder("p2", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobOrder("p1", []string{"c", "b", "a"}); err != nil {
		t.Fatal(err)
	}
	for name, ids := range map[string][]string{"unknown": {"a", "missing"}, "foreign": {"a", "x"}, "duplicate": {"a", "a"}} {
		if err := store.SaveJobOrder("p1", ids); !errors.Is(err, ErrInvalidJobOrder) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if got := listedProjectOrder(t, store, "p1"); got != "c,b,a" {
			t.Fatalf("%s: order = %s", name, got)
		}
	}
	if got, _ := store.GetJob("x"); got.Position != 1 {
		t.Fatalf("other project position = %d", got.Position)
	}
}

func TestJobPositionMigrationDefaultsToUnorderedOnOldDatabase(t *testing.T) {
	dir := t.TempDir()
	store := seedOrderStore(t, dir)
	if _, err := store.db.Exec(`ALTER TABLE recurring_jobs DROP COLUMN position`); err != nil {
		t.Fatalf("drop column to simulate an older database: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for open := 1; open <= 2; open++ {
		store, err := NewSQLiteStore(dir)
		if err != nil {
			t.Fatalf("open %d: %v", open, err)
		}
		if got := listedProjectOrder(t, store, "p1"); got != "c,b,a" {
			t.Fatalf("open %d: order = %s", open, got)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
