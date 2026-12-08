package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInlineJobInstructionsConvertsFileToText(t *testing.T) {
	server, _ := newUnifiedAgentsTestServer(t)
	path := filepath.Join(t.TempDir(), "daily.md")
	if err := os.WriteFile(path, []byte("  # Digest\nSend it.\n"), 0o600); err != nil {
		t.Fatalf("write instruction file: %v", err)
	}

	body := `{"name":"Digest","schedule_text":"every day at 10:30","schedule_cron":"30 10 * * *","task_prompt_source":"file","task_prompt_file":"` + path + `","enabled":true}`
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs", strings.NewReader(body)))
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	var created JobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}

	rec = httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs/"+created.ID+"/inline-instructions", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("inline status = %d: %s", rec.Code, rec.Body.String())
	}
	var converted JobResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &converted); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if converted.TaskPromptSource != "text" || converted.TaskPromptFile != "" || converted.TaskPrompt != "# Digest\nSend it." {
		t.Fatalf("converted job = source %q file %q prompt %q", converted.TaskPromptSource, converted.TaskPromptFile, converted.TaskPrompt)
	}

	rec = httptest.NewRecorder()
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/jobs/"+created.ID+"/inline-instructions", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("second inline status = %d, want 400", rec.Code)
	}
}
