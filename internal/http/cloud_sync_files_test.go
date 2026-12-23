package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/A2gent/brute/internal/cloudsync"
)

func previewCloudFiles(t *testing.T, server *Server, ref cloudRef, download string) (int, map[string]cloudSyncFile) {
	t.Helper()
	rec := httptest.NewRecorder()
	query := url.Values{"kind": {ref.Kind}, "key": {ref.Key}, "download": {download}}
	server.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cloud-sync/files?"+query.Encode(), nil))
	var response struct {
		Files []cloudSyncFile `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("%s: %v", rec.Body.String(), err)
	}
	files := map[string]cloudSyncFile{}
	for _, file := range response.Files {
		files[file.Path] = file
	}
	return rec.Code, files
}

func putFakeCloudItem(t *testing.T, items map[cloudRef]fakeCloudItem, ref cloudRef, files cloudsync.Files) {
	t.Helper()
	packed, err := cloudsync.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	items[ref] = fakeCloudItem{ref.Key, files.Hash(), packed}
}

func TestCloudSyncFilesShowsWhatDownloadChanges(t *testing.T) {
	cloud, items := newFakeCloud(t)
	server, soul := newCloudSyncMachine(t, cloud.URL)
	skill := cloudRef{cloudKindSkill, "review"}
	dir := filepath.Join(soul, "skills/review")
	writeCloudSyncFile(t, filepath.Join(dir, "SKILL.md"), "Old")
	writeCloudSyncFile(t, filepath.Join(dir, "same.md"), "Same")
	writeCloudSyncFile(t, filepath.Join(dir, "gone.md"), "Gone")
	writeCloudSyncFile(t, filepath.Join(dir, ".env"), "TOKEN=secret")

	code, files := previewCloudFiles(t, server, skill, "")
	if code != http.StatusOK || len(files) != 3 || files["SKILL.md"].Change != "" || *files["SKILL.md"].Local != "Old" {
		t.Fatalf("local only = %d %+v", code, files)
	}

	if code, _ := previewCloudFiles(t, server, skill, "1"); code != http.StatusNotFound {
		t.Fatalf("download preview without a cloud copy = %d", code)
	}

	putFakeCloudItem(t, items, skill, cloudsync.Files{
		"SKILL.md": {Data: []byte("New")},
		"same.md":  {Data: []byte("Same")},
		"run.sh":   {Data: []byte("echo hi")},
		"logo.png": {Data: []byte{0x89, 0, 1}},
	})
	_, files = previewCloudFiles(t, server, skill, "1")
	changes := map[string]string{}
	for name, file := range files {
		changes[name] = file.Change
	}
	for name, want := range map[string]string{"SKILL.md": "changed", "same.md": "", "gone.md": "removed", "run.sh": "added", "logo.png": "added"} {
		if got, ok := changes[name]; !ok || got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if *files["SKILL.md"].Local != "Old" || *files["SKILL.md"].Cloud != "New" || *files["run.sh"].Cloud != "echo hi" || files["logo.png"].Cloud != nil {
		t.Fatalf("contents = %+v", files)
	}
	if got := readCloudSyncFile(t, filepath.Join(dir, "SKILL.md")); got != "Old" {
		t.Fatalf("preview changed the local file to %q", got)
	}
	if code, _ := previewCloudFiles(t, server, cloudRef{cloudKindSkill, "../evil"}, ""); code != http.StatusBadRequest {
		t.Fatalf("foreign path = %d", code)
	}
	if code, _ := previewCloudFiles(t, server, cloudRef{cloudKindSkill, "missing"}, ""); code != http.StatusNotFound {
		t.Fatalf("missing = %d", code)
	}
}

func TestCloudSyncFilesReadsLocalCopyWhenDisconnected(t *testing.T) {
	server, soul := newCloudSyncMachine(t, "http://127.0.0.1:1")
	writeCloudSyncFile(t, filepath.Join(soul, "skills/notes.md"), "Notes")
	code, files := previewCloudFiles(t, server, cloudRef{cloudKindSkill, "notes.md"}, "")
	if code != http.StatusOK || files["notes.md"].Local == nil || *files["notes.md"].Local != "Notes" {
		t.Fatalf("files = %d %+v", code, files)
	}
	if code, _ := previewCloudFiles(t, server, cloudRef{cloudKindSkill, "notes.md"}, "1"); code != http.StatusBadGateway {
		t.Fatalf("offline download preview = %d", code)
	}
	if code, _ := previewCloudFiles(t, server, cloudRef{cloudKindSkill, "missing"}, ""); code != http.StatusBadGateway {
		t.Fatalf("missing = %d", code)
	}
}

func TestCloudSyncRefusesVersionNewerThanPreviewed(t *testing.T) {
	cloud, items := newFakeCloud(t)
	server, soul := newCloudSyncMachine(t, cloud.URL)
	skill := cloudRef{cloudKindSkill, "notes.md"}
	putFakeCloudItem(t, items, skill, cloudsync.Files{"notes.md": {Data: []byte("Seen")}})
	seen := items[skill].hash
	pull := func() cloudSyncResult {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"items": []map[string]string{{"kind": skill.Kind, "key": skill.Key, "cloud_hash": seen}}})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/cloud-sync/pull", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		server.router.ServeHTTP(rec, req)
		var response struct {
			Results []cloudSyncResult `json:"results"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Results) != 1 {
			t.Fatalf("pull = %s, %v", rec.Body.String(), err)
		}
		return response.Results[0]
	}

	putFakeCloudItem(t, items, skill, cloudsync.Files{"notes.md": {Data: []byte("Newer")}})
	if result := pull(); result.OK {
		t.Fatal("installed a version the user has not seen")
	}
	putFakeCloudItem(t, items, skill, cloudsync.Files{"notes.md": {Data: []byte("Seen")}})
	if result := pull(); !result.OK {
		t.Fatalf("pull = %s", result.Error)
	}
	if got := readCloudSyncFile(t, filepath.Join(soul, "skills/notes.md")); got != "Seen" {
		t.Fatalf("notes = %q", got)
	}
}
