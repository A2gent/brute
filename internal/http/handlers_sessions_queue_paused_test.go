package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func TestCreateSerialSessionCanStartPaused(t *testing.T) {
	store, err := storage.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.WorkDir = t.TempDir()

	sessionManager := session.NewManager(store)
	server := NewServer(cfg, nil, tools.NewManager(cfg.WorkDir), sessionManager, store, speechcache.New(0), 0)
	api := httptest.NewServer(server.router)
	defer api.Close()

	body, _ := json.Marshal(map[string]interface{}{
		"task":         "paused task",
		"queued":       true,
		"queue_mode":   "serial",
		"queue_paused": true,
		"metadata":     map[string]interface{}{sessionSkipTelegramSyncKey: true},
	})
	resp, err := api.Client().Post(api.URL+"/sessions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}

	fresh, err := sessionManager.Get(created.ID)
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if fresh.Status != session.StatusQueued || !sessionIsQueuePaused(fresh) {
		t.Fatalf("status = %s paused = %v, want queued and paused", fresh.Status, sessionIsQueuePaused(fresh))
	}
	candidates, err := server.serialQueueCandidates(serialQueueScopeForSession(fresh))
	if err != nil {
		t.Fatalf("list queue candidates: %v", err)
	}
	for _, c := range candidates {
		if c.ID == fresh.ID {
			t.Fatalf("paused session must not be a runnable queue candidate")
		}
	}
}
