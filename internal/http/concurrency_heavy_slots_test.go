//go:build !windows

package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2gent/brute/internal/heavyslot"
)

func TestUpdateConcurrencySetsHeavySlotCapacity(t *testing.T) {
	t.Setenv(heavyslot.DirEnv, t.TempDir())
	server, _, _ := newNamedQueueProjectServer(t, nil)
	capacity := func() int {
		t.Helper()
		usage := server.concurrencyStatus().HeavySlots
		if usage == nil {
			t.Fatal("no heavy slots in the status")
		}
		return usage.Capacity
	}

	putConcurrency(t, server, `{"max_sessions":5,"heavy_slot_capacity":2}`)
	if got := capacity(); got != 2 {
		t.Fatalf("capacity = %d, want 2", got)
	}
	putConcurrency(t, server, `{"max_sessions":6}`)
	if got := capacity(); got != 2 {
		t.Fatalf("a request without the field changed capacity to %d", got)
	}

	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"max_sessions":7,"heavy_slot_capacity":-1}`)
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/concurrency", body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := server.loadConcurrencyConfig().MaxSessions; got != 6 || capacity() != 2 {
		t.Fatalf("a refused request was partly saved: max sessions %d", got)
	}

	putConcurrency(t, server, `{"max_sessions":6,"heavy_slot_capacity":0}`)
	if got := capacity(); got != 0 {
		t.Fatalf("capacity = %d, want the default", got)
	}
}
