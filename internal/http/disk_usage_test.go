package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
)

const kib = 1 << 10

func writeSizedFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func buildDiskUsageFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeSizedFile(t, filepath.Join(root, "big", "huge.bin"), 512*kib)
	writeSizedFile(t, filepath.Join(root, "big", "nested", "deep", "mid.bin"), 256*kib)
	writeSizedFile(t, filepath.Join(root, "medium", "a.bin"), 128*kib)
	for i := 0; i < 5; i++ {
		writeSizedFile(t, filepath.Join(root, "tiny", "f"+string(rune('a'+i))), 4*kib)
	}
	writeSizedFile(t, filepath.Join(root, "top.bin"), 200*kib)
	writeSizedFile(t, filepath.Join(root, "small.txt"), 4*kib)
	return root
}

func testScanOptions() diskScanOptions {
	return diskScanOptions{minKeepSize: 64 * kib, maxChildren: 60, maxDepth: 12, topFiles: 3, workers: 4}
}

func childByName(n *diskNode, name string) *diskNode {
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestScanDiskUsageTree(t *testing.T) {
	root := buildDiskUsageFixture(t)
	progress := &scanProgress{}
	node, largest, err := scanDiskUsageWithOptions(context.Background(), root, progress, testScanOptions())
	if err != nil {
		t.Fatal(err)
	}
	if node.Name != root || node.Kind != "dir" {
		t.Fatalf("root node = %+v", node)
	}
	if node.Files != 10 || progress.files.Load() != 10 {
		t.Fatalf("files = %d progress = %d", node.Files, progress.files.Load())
	}
	if node.Size < (512+256+128+200+24)*kib || progress.bytes.Load() != node.Size {
		t.Fatalf("size = %d progress = %d", node.Size, progress.bytes.Load())
	}
	for i := 1; i < len(node.Children); i++ {
		if node.Children[i-1].Size < node.Children[i].Size {
			t.Fatalf("children not sorted by size desc: %+v", node.Children)
		}
	}
	big := childByName(node, "big")
	if big == nil || big.Kind != "dir" || big.Files != 2 {
		t.Fatalf("big = %+v", big)
	}
	if f := childByName(big, "huge.bin"); f == nil || f.Kind != "file" || f.Files != 0 || f.Children != nil {
		t.Fatalf("huge.bin = %+v", f)
	}
	if childByName(childByName(childByName(big, "nested"), "deep"), "mid.bin") == nil {
		t.Fatal("deep file missing")
	}
	if childByName(node, "top.bin") == nil || childByName(node, "medium") == nil {
		t.Fatalf("expected top.bin and medium kept: %+v", node.Children)
	}
	if childByName(node, "tiny") != nil {
		t.Fatal("tiny dir should be merged into other")
	}
	var other *diskNode
	for _, c := range node.Children {
		if c.Kind == "other" {
			other = c
		}
	}
	if other == nil || other.Name != "2 smaller items" || other.Size < 24*kib {
		t.Fatalf("other = %+v", other)
	}
	if len(largest) != 3 || filepath.Base(largest[0].Path) != "huge.bin" || filepath.Base(largest[1].Path) != "mid.bin" || filepath.Base(largest[2].Path) != "top.bin" {
		t.Fatalf("largest = %+v", largest)
	}
	if !filepath.IsAbs(largest[0].Path) {
		t.Fatalf("largest path not absolute: %s", largest[0].Path)
	}
}

func TestScanDiskUsagePruningLimits(t *testing.T) {
	root := buildDiskUsageFixture(t)
	opts := testScanOptions()
	opts.maxChildren = 1
	opts.maxDepth = 1
	node, _, err := scanDiskUsageWithOptions(context.Background(), root, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(node.Children) != 2 || node.Children[0].Name != "big" || node.Children[1].Kind != "other" {
		t.Fatalf("children = %+v", node.Children)
	}
	big := node.Children[0]
	if len(big.Children) != 1 || big.Children[0].Kind != "other" || big.Children[0].Name != "2 smaller items" || big.Children[0].Size != big.Size {
		t.Fatalf("big children at max depth = %+v", big.Children)
	}
}

func TestScanDiskUsageSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeSizedFile(t, filepath.Join(outside, "target.bin"), 256*kib)
	writeSizedFile(t, filepath.Join(root, "own.bin"), 4*kib)
	if err := os.Symlink(outside, filepath.Join(root, "dirlink")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if err := os.Symlink(filepath.Join(outside, "target.bin"), filepath.Join(root, "filelink")); err != nil {
		t.Fatal(err)
	}
	node, largest, err := scanDiskUsageWithOptions(context.Background(), root, nil, testScanOptions())
	if err != nil {
		t.Fatal(err)
	}
	if node.Files != 1 || node.Size >= 256*kib {
		t.Fatalf("symlink followed: %+v", node)
	}
	for _, f := range largest {
		if strings.HasSuffix(filepath.Base(f.Path), "link") {
			t.Fatalf("symlink in largest: %+v", largest)
		}
	}
}

func TestScanDiskUsageCountsHardlinksOnce(t *testing.T) {
	root := t.TempDir()
	writeSizedFile(t, filepath.Join(root, "a", "data.bin"), 256*kib)
	if err := os.MkdirAll(filepath.Join(root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(root, "a", "data.bin"), filepath.Join(root, "b", "data.bin")); err != nil {
		t.Skip("hardlinks unsupported:", err)
	}
	node, largest, err := scanDiskUsageWithOptions(context.Background(), root, nil, testScanOptions())
	if err != nil {
		t.Fatal(err)
	}
	if node.Files != 1 || node.Size >= 512*kib || len(largest) != 1 {
		t.Fatalf("hardlink counted twice: %+v largest %+v", node, largest)
	}
}

func TestDiskUsageCacheLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, diskUsageCacheFile)

	for _, bad := range []string{`{bad`, `{"root":{}}`} {
		writeSizedFile(t, path, 0)
		os.WriteFile(path, []byte(bad), 0o644)
		m := &diskUsageManager{}
		if st := m.snapshot(path); st.Status != diskUsageStatusIdle || st.Root != nil {
			t.Fatalf("cache %s loaded as %+v", bad, st)
		}
	}

	os.WriteFile(path, []byte(`{"path":"/x","root":{"name":"/x","kind":"dir","size":1,"files":0,"children":[]}}`), 0o644)
	m := &diskUsageManager{}
	st := m.snapshot(path)
	data, _ := json.Marshal(st)
	if st.Status != diskUsageStatusDone || !strings.Contains(string(data), `"children":[]`) {
		t.Fatalf("cached state %s", data)
	}
}

func TestDefaultDiskUsageRootIsMainVolume(t *testing.T) {
	root := defaultDiskUsageRoot()
	if !filepath.IsAbs(root) {
		t.Fatalf("root not absolute: %s", root)
	}
	if home, err := os.UserHomeDir(); err == nil && root == home {
		t.Fatalf("default root must not be home dir: %s", root)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Fatalf("root is not a directory: %s", root)
	}
}

func TestScanDiskUsageRejectsFile(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "x")
	writeSizedFile(t, file, 1)
	if _, _, err := scanDiskUsage(context.Background(), file, nil); err == nil {
		t.Fatal("expected error for file root")
	}
}

func TestDiskNodeJSONChildren(t *testing.T) {
	data, _ := json.Marshal(&diskNode{Name: "d", Kind: "dir"})
	if !strings.Contains(string(data), `"children":[]`) {
		t.Fatalf("empty dir: %s", data)
	}
	data, _ = json.Marshal(&diskNode{Name: "f", Kind: "file", Size: 1})
	if strings.Contains(string(data), "children") {
		t.Fatalf("file: %s", data)
	}
}

func decodeDiskUsageState(t *testing.T, rec *httptest.ResponseRecorder) diskUsageState {
	t.Helper()
	var st diskUsageState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return st
}

func TestDiskUsageHandlerFlow(t *testing.T) {
	prev, prevByPath := globalDiskUsage, pathDiskUsage
	globalDiskUsage, pathDiskUsage = &diskUsageManager{}, map[string]*diskUsageManager{}
	t.Cleanup(func() { globalDiskUsage, pathDiskUsage = prev, prevByPath })

	dataDir := t.TempDir()
	s := &Server{config: &config.Config{DataPath: dataDir}}
	root := buildDiskUsageFixture(t)

	rec := httptest.NewRecorder()
	s.handleDiskUsage(rec, httptest.NewRequest(http.MethodGet, "/system/disk-usage", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"root":null`) || !strings.Contains(rec.Body.String(), `"largest_files":[]`) {
		t.Fatalf("initial GET %d %s", rec.Code, rec.Body.String())
	}
	if st := decodeDiskUsageState(t, rec); st.Status != diskUsageStatusIdle {
		t.Fatalf("initial status %q", st.Status)
	}

	for _, body := range []string{`{"path":"relative"}`, `{"path":"/definitely/missing/dir"}`, `{bad`} {
		rec = httptest.NewRecorder()
		s.handleDiskUsageScan(rec, httptest.NewRequest(http.MethodPost, "/system/disk-usage/scan", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("body %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	s.handleDiskUsageScan(rec, httptest.NewRequest(http.MethodPost, "/system/disk-usage/scan", strings.NewReader(`{"path":"`+root+`"}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("scan %d %s", rec.Code, rec.Body.String())
	}
	if st := decodeDiskUsageState(t, rec); st.Path != root || st.StartedAt == "" || (st.Status != diskUsageStatusRunning && st.Status != diskUsageStatusDone) {
		t.Fatalf("scan state %+v", st)
	}

	pathURL := "/system/disk-usage?path=" + url.QueryEscape(root)
	var st diskUsageState
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rec = httptest.NewRecorder()
		s.handleDiskUsage(rec, httptest.NewRequest(http.MethodGet, pathURL, nil))
		st = decodeDiskUsageState(t, rec)
		if st.Status != diskUsageStatusRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Status != diskUsageStatusDone || st.Root == nil || st.Root.Name != root || st.FilesScanned != 10 || st.FinishedAt == "" || len(st.LargestFiles) == 0 {
		t.Fatalf("final state %+v", st)
	}

	rec = httptest.NewRecorder()
	s.handleDiskUsage(rec, httptest.NewRequest(http.MethodGet, "/system/disk-usage", nil))
	if device := decodeDiskUsageState(t, rec); device.Status != diskUsageStatusIdle || device.Root != nil {
		t.Fatalf("folder scan leaked into device scan: %+v", device)
	}

	cacheFile := diskUsageCachePath(dataDir, root)
	for _, err := os.Stat(cacheFile); err != nil; _, err = os.Stat(cacheFile) {
		if time.Now().After(deadline) {
			t.Fatalf("cache not written: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	pathDiskUsage = map[string]*diskUsageManager{}
	rec = httptest.NewRecorder()
	s.handleDiskUsage(rec, httptest.NewRequest(http.MethodGet, pathURL, nil))
	if cached := decodeDiskUsageState(t, rec); cached.Status != diskUsageStatusDone || cached.Root == nil || cached.Path != root {
		t.Fatalf("cached state %+v", cached)
	}
}
