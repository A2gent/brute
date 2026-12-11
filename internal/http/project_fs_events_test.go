package http

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandleProjectFsEventsEmitsOnCreateAndDelete(t *testing.T) {
	fsEventsPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { fsEventsPollInterval = time.Second })
	server, projectID, projectDir := newProjectFileTestServer(t)
	if err := os.Mkdir(filepath.Join(projectDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(server.router)
	defer ts.Close()
	resp, err := ts.Client().Get(ts.URL + "/projects/fs/events?projectID=" + url.QueryEscape(projectID) + "&dir=&dir=sub")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 16)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if strings.HasPrefix(scanner.Text(), "data: ") {
				lines <- scanner.Text()
			}
		}
	}()
	expectEvent := func(step string) {
		t.Helper()
		select {
		case line := <-lines:
			if line != `data: {"dirs":["sub"],"type":"fs_changed"}` {
				t.Fatalf("%s: unexpected event %q", step, line)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no fs_changed event", step)
		}
	}

	file := filepath.Join(projectDir, "sub", "new.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	expectEvent("create")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	expectEvent("delete")
}

func TestHandleProjectFsEventsRejectsDirOutsideRoot(t *testing.T) {
	server, projectID, _ := newProjectFileTestServer(t)
	for _, dir := range []string{"../outside", "/etc"} {
		req := httptest.NewRequest(http.MethodGet, "/projects/fs/events?projectID="+url.QueryEscape(projectID)+"&dir="+url.QueryEscape(dir), nil)
		rec := httptest.NewRecorder()
		server.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("dir %q: expected 400, got %d", dir, rec.Code)
		}
	}
}
