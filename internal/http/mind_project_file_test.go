package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/filesearch"
	"github.com/A2gent/brute/internal/session"
	"github.com/A2gent/brute/internal/speechcache"
	"github.com/A2gent/brute/internal/storage"
	"github.com/A2gent/brute/internal/tools"
)

func TestProjectFileEditorAllowsCodeFiles(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	srcDir := filepath.Join(projectDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create source directory: %v", err)
	}
	filePath := filepath.Join(srcDir, "app.ts")
	initialContent := "export const answer = 42;\n"
	if err := os.WriteFile(filePath, []byte(initialContent), 0o644); err != nil {
		t.Fatalf("failed to write code file: %v", err)
	}

	rec := requestProjectFile(t, server, http.MethodGet, projectID, "src/app.ts", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
	var loaded MindFileResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if loaded.Content != initialContent {
		t.Fatalf("expected %q, got %q", initialContent, loaded.Content)
	}

	updatedContent := "export const answer = 43;\n"
	payload, err := json.Marshal(UpdateMindFileRequest{
		Path:    "src/app.ts",
		Content: updatedContent,
	})
	if err != nil {
		t.Fatalf("failed to marshal request: %v", err)
	}
	rec = requestProjectFile(t, server, http.MethodPut, projectID, "", bytes.NewReader(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
	written, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("failed to read written file: %v", err)
	}
	if string(written) != updatedContent {
		t.Fatalf("expected saved content %q, got %q", updatedContent, string(written))
	}
}

func TestProjectFileEditorCreatesMissingParentFolders(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	payload, err := json.Marshal(UpdateMindFileRequest{
		Path:    "docs/password-restoration.md",
		Content: "# Password restoration\n",
	})
	if err != nil {
		t.Fatalf("failed to marshal request: %v", err)
	}

	rec := requestProjectFile(t, server, http.MethodPut, projectID, "", bytes.NewReader(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}

	written, err := os.ReadFile(filepath.Join(projectDir, "docs", "password-restoration.md"))
	if err != nil {
		t.Fatalf("failed to read created file: %v", err)
	}
	if string(written) != "# Password restoration\n" {
		t.Fatalf("expected saved content, got %q", string(written))
	}
}

func TestProjectFileEditorRejectsAbsolutePathWithProjectRootMessage(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	filePath := filepath.Join(projectDir, "app.ts")
	if err := os.WriteFile(filePath, []byte("export const answer = 42;\n"), 0o644); err != nil {
		t.Fatalf("failed to write code file: %v", err)
	}

	rec := requestProjectFile(t, server, http.MethodGet, projectID, filePath, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "project root") {
		t.Fatalf("expected project root validation message, got %s", body)
	}
	if strings.Contains(body, "My Mind") {
		t.Fatalf("project file validation should not mention My Mind, got %s", body)
	}
}

func TestProjectFileEditorAllowsMovingMediaFiles(t *testing.T) {
	tests := []struct {
		name     string
		fromPath string
		toPath   string
	}{
		{name: "image", fromPath: "screenshots/capture.png", toPath: "archive/capture.png"},
		{name: "video", fromPath: "clips/demo.mp4", toPath: "archive/demo.mp4"},
		{name: "image with spaces", fromPath: "IMAGE 2026-07-16 16 11 29.jpg", toPath: "photos/IMAGE 2026-07-16 16 11 29.jpg"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, projectID, projectDir := newProjectFileTestServer(t)
			fromFullPath := filepath.Join(projectDir, filepath.FromSlash(tt.fromPath))
			if err := os.MkdirAll(filepath.Dir(fromFullPath), 0o755); err != nil {
				t.Fatalf("failed to create parent directory: %v", err)
			}
			content := []byte("binary-preview-content")
			if err := os.WriteFile(fromFullPath, content, 0o644); err != nil {
				t.Fatalf("failed to write test file: %v", err)
			}
			toFullPath := filepath.Join(projectDir, filepath.FromSlash(tt.toPath))
			if err := os.MkdirAll(filepath.Dir(toFullPath), 0o755); err != nil {
				t.Fatalf("failed to create destination directory: %v", err)
			}

			payload, err := json.Marshal(MoveMindFileRequest{
				FromPath: tt.fromPath,
				ToPath:   tt.toPath,
			})
			if err != nil {
				t.Fatalf("failed to marshal request: %v", err)
			}
			rec := requestProjectFileMove(t, server, projectID, bytes.NewReader(payload))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
			}

			if _, err := os.Stat(fromFullPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected source file to be moved, stat err=%v", err)
			}
			moved, err := os.ReadFile(toFullPath)
			if err != nil {
				t.Fatalf("failed to read moved file: %v", err)
			}
			if !bytes.Equal(moved, content) {
				t.Fatalf("expected moved file content %q, got %q", content, moved)
			}
		})
	}
}

func TestProjectFileEditorAllowsDeletingMediaFiles(t *testing.T) {
	tests := []struct {
		name string
		path string
	}{
		{name: "image", path: "screenshots/capture.png"},
		{name: "video", path: "clips/demo.mp4"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, projectID, projectDir := newProjectFileTestServer(t)
			fullPath := filepath.Join(projectDir, filepath.FromSlash(tt.path))
			if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
				t.Fatalf("failed to create parent directory: %v", err)
			}
			if err := os.WriteFile(fullPath, []byte("binary-preview-content"), 0o644); err != nil {
				t.Fatalf("failed to write test file: %v", err)
			}

			rec := requestProjectFile(t, server, http.MethodDelete, projectID, tt.path, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
			}
			if _, err := os.Stat(fullPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected deleted file to be missing, stat err=%v", err)
			}
		})
	}
}

func TestProjectFileOpenAllowsFilesLargerThanEditLimit(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)
	content := bytes.Repeat([]byte("a"), maxProjectEditableFileBytes+1)
	if err := os.WriteFile(filepath.Join(projectDir, "design.design.html"), content, 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	rec := requestProjectFile(t, server, http.MethodGet, projectID, "design.design.html", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
}

func TestProjectFileSaveAllowsLargeHTMLOnly(t *testing.T) {
	server, projectID, _ := newProjectFileTestServer(t)
	content := strings.Repeat("a", maxProjectEditableFileBytes+1)
	for path, want := range map[string]int{"shop.design.html": http.StatusOK, "large.txt": http.StatusBadRequest} {
		body, err := json.Marshal(UpdateMindFileRequest{Path: path, Content: content})
		if err != nil {
			t.Fatal(err)
		}
		rec := requestProjectFile(t, server, http.MethodPut, projectID, path, bytes.NewReader(body))
		if rec.Code != want {
			t.Fatalf("%s: expected status %d, got %d", path, want, rec.Code)
		}
	}
}

func TestProjectFileEditorRejectsUnsupportedFiles(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		content     []byte
		wantMessage string
	}{
		{
			name:        "image extension",
			path:        "logo.png",
			content:     []byte("not actually an image\n"),
			wantMessage: "Images and videos cannot be opened",
		},
		{
			name:        "oversized text",
			path:        "large.txt",
			content:     bytes.Repeat([]byte("a"), maxProjectOpenableFileBytes+1),
			wantMessage: "File is too large to open",
		},
		{
			name:        "too many lines",
			path:        "many-lines.txt",
			content:     []byte(strings.Repeat("x\n", maxProjectEditableFileLines+1)),
			wantMessage: "File has too many lines to open",
		},
		{
			name:        "binary content",
			path:        "data.bin",
			content:     []byte{'a', 0, 'b'},
			wantMessage: "File must be UTF-8 text to open",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, projectID, projectDir := newProjectFileTestServer(t)
			fullPath := filepath.Join(projectDir, filepath.FromSlash(tt.path))
			if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
				t.Fatalf("failed to create parent directory: %v", err)
			}
			if err := os.WriteFile(fullPath, tt.content, 0o644); err != nil {
				t.Fatalf("failed to write test file: %v", err)
			}

			rec := requestProjectFile(t, server, http.MethodGet, projectID, tt.path, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantMessage) {
				t.Fatalf("expected response to contain %q, got %s", tt.wantMessage, rec.Body.String())
			}
		})
	}
}

func TestProjectFileRawAllowsLargePDF(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	pdfPath := filepath.Join(projectDir, "docs", "manual.pdf")
	if err := os.MkdirAll(filepath.Dir(pdfPath), 0o755); err != nil {
		t.Fatalf("failed to create docs directory: %v", err)
	}
	pdfContent := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("0"), maxProjectEditableFileBytes+1)...)
	if err := os.WriteFile(pdfPath, pdfContent, 0o644); err != nil {
		t.Fatalf("failed to write pdf file: %v", err)
	}

	rec := requestProjectFileRaw(t, server, projectID, "docs/manual.pdf")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/pdf") {
		t.Fatalf("expected application/pdf content type, got %q", got)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, pdfContent) {
		t.Fatalf("expected raw pdf body length %d, got %d", len(pdfContent), len(got))
	}
}

func TestProjectFileRawAllowsLargeGLB(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	glbPath := filepath.Join(projectDir, "assets", "chicken.glb")
	if err := os.MkdirAll(filepath.Dir(glbPath), 0o755); err != nil {
		t.Fatalf("failed to create assets directory: %v", err)
	}
	glbContent := append([]byte("glTF"), bytes.Repeat([]byte{0}, maxProjectEditableFileBytes+1)...)
	if err := os.WriteFile(glbPath, glbContent, 0o644); err != nil {
		t.Fatalf("failed to write glb file: %v", err)
	}

	rec := requestProjectFileRaw(t, server, projectID, "assets/chicken.glb")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "model/gltf-binary") {
		t.Fatalf("expected model/gltf-binary content type, got %q", got)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, glbContent) {
		t.Fatalf("expected raw glb body length %d, got %d", len(glbContent), len(got))
	}
}

func TestProjectTextFileEndpointDoesNotApplyTextSizeLimitToGLB(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	glbPath := filepath.Join(projectDir, "large.glb")
	glbContent := append([]byte("glTF"), bytes.Repeat([]byte{0}, maxProjectEditableFileBytes+1)...)
	if err := os.WriteFile(glbPath, glbContent, 0o644); err != nil {
		t.Fatalf("failed to write glb file: %v", err)
	}

	rec := requestProjectFile(t, server, http.MethodGet, projectID, "large.glb", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "File is too large to open") {
		t.Fatalf("expected glb-specific response, got size-limit response: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "GLB files can be opened in the project preview") {
		t.Fatalf("expected glb preview response, got %s", rec.Body.String())
	}
}

func TestProjectFileRawAllowsImagePreview(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	imagePath := filepath.Join(projectDir, "img", "Screenshot 2024-10-26 at 01.17.51.png")
	if err := os.MkdirAll(filepath.Dir(imagePath), 0o755); err != nil {
		t.Fatalf("failed to create img directory: %v", err)
	}
	imageContent := []byte("\x89PNG\r\n\x1a\npreview-image")
	if err := os.WriteFile(imagePath, imageContent, 0o644); err != nil {
		t.Fatalf("failed to write image file: %v", err)
	}

	rec := requestProjectFileRaw(t, server, projectID, "img/Screenshot 2024-10-26 at 01.17.51.png")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "image/png") {
		t.Fatalf("expected image/png content type, got %q", got)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, imageContent) {
		t.Fatalf("expected raw image body length %d, got %d", len(imageContent), len(got))
	}
}

func TestProjectPreviewServesHTMLAndSiblingAsset(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	modelDir := filepath.Join(projectDir, "robotic-beehive", "model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatalf("failed to create model directory: %v", err)
	}
	htmlContent := []byte("<!doctype html><html><body>hive</body></html>")
	jsContent := []byte("export const hive = 1;\n")
	if err := os.WriteFile(filepath.Join(modelDir, "index.html"), htmlContent, 0o644); err != nil {
		t.Fatalf("failed to write html file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "scene.js"), jsContent, 0o644); err != nil {
		t.Fatalf("failed to write js file: %v", err)
	}

	htmlRec := requestProjectFilePreview(t, server, projectID, "robotic-beehive/model/index.html")
	if htmlRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d location %q body %s", http.StatusOK, htmlRec.Code, htmlRec.Header().Get("Location"), htmlRec.Body.String())
	}
	if got := htmlRec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("expected text/html content type, got %q", got)
	}
	if csp := htmlRec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("expected sandbox CSP without allow-same-origin, got %q", csp)
	}
	if htmlRec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected CORS header on html preview")
	}
	if !bytes.Equal(htmlRec.Body.Bytes(), htmlContent) {
		t.Fatalf("expected html body %q, got %q", htmlContent, htmlRec.Body.Bytes())
	}

	jsRec := requestProjectFilePreview(t, server, projectID, "robotic-beehive/model/scene.js")
	if jsRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, jsRec.Code, jsRec.Body.String())
	}
	if got := jsRec.Header().Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Fatalf("expected javascript content type, got %q", got)
	}
	if jsRec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected CORS header on sibling asset")
	}
	if !bytes.Equal(jsRec.Body.Bytes(), jsContent) {
		t.Fatalf("expected js body %q, got %q", jsContent, jsRec.Body.Bytes())
	}
}

func TestProjectPreviewRejectsPathEscape(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)
	outside := filepath.Join(filepath.Dir(projectDir), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatalf("failed to write outside file: %v", err)
	}

	rec := requestProjectFilePreview(t, server, projectID, "..%2Fsecret.txt")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret") && !strings.Contains(rec.Body.String(), "escapes") && !strings.Contains(rec.Body.String(), "invalid") && !strings.Contains(rec.Body.String(), "Failed to access") {
		t.Fatalf("expected escape rejection, got %s", rec.Body.String())
	}
}

func TestProjectTextFileEndpointDoesNotApplyTextSizeLimitToPDF(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	pdfPath := filepath.Join(projectDir, "large.pdf")
	pdfContent := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("0"), maxProjectEditableFileBytes+1)...)
	if err := os.WriteFile(pdfPath, pdfContent, 0o644); err != nil {
		t.Fatalf("failed to write pdf file: %v", err)
	}

	rec := requestProjectFile(t, server, http.MethodGet, projectID, "large.pdf", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "File is too large to open") {
		t.Fatalf("expected pdf-specific response, got size-limit response: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "PDF files can be opened in the project preview") {
		t.Fatalf("expected pdf preview response, got %s", rec.Body.String())
	}
}

func TestProjectSearchFindsCodeFileByPath(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	targetPath := "spec/models/spareto/search/query_spec.rb"
	fullPath := filepath.Join(projectDir, filepath.FromSlash(targetPath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("failed to create parent directory: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte("RSpec.describe Spareto::Search::Query do\nend\n"), 0o644); err != nil {
		t.Fatalf("failed to write code file: %v", err)
	}

	queries := []string{
		targetPath,
		`"` + targetPath + `"`,
		"./" + targetPath,
		strings.ReplaceAll(targetPath, "/", "\\"),
	}
	for _, query := range queries {
		t.Run(query, func(t *testing.T) {
			rec := requestProjectSearch(t, server, projectID, query)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
			}

			var response ProjectSearchResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatalf("failed to decode response: %v", err)
			}
			if len(response.FileNameMatches) == 0 {
				t.Fatalf("expected filename match for %q, got none", targetPath)
			}
			if response.FileNameMatches[0].Path != targetPath {
				t.Fatalf("expected first filename match %q, got %q", targetPath, response.FileNameMatches[0].Path)
			}
		})
	}
}

func TestProjectSearchSearchesCodeFileContent(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	targetPath := "spec/models/spareto/search/query_spec.rb"
	fullPath := filepath.Join(projectDir, filepath.FromSlash(targetPath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("failed to create parent directory: %v", err)
	}
	if err := os.WriteFile(fullPath, []byte("RSpec.describe Spareto::Search::Query do\nend\n"), 0o644); err != nil {
		t.Fatalf("failed to write code file: %v", err)
	}

	rec := requestProjectSearch(t, server, projectID, "Spareto::Search::Query")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}

	var response ProjectSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if len(response.ContentMatches) == 0 {
		t.Fatalf("expected content match for %q, got none", targetPath)
	}
	if response.ContentMatches[0].Path != targetPath {
		t.Fatalf("expected first content match %q, got %q", targetPath, response.ContentMatches[0].Path)
	}
	if response.ContentMatches[0].Line != 1 {
		t.Fatalf("expected content match on line 1, got line %d", response.ContentMatches[0].Line)
	}
}

func TestProjectSearchFileModeSkipsContentMatches(t *testing.T) {
	server, projectID, projectDir := newProjectFileTestServer(t)

	if err := os.WriteFile(filepath.Join(projectDir, "app.ts"), []byte("export const onlyContentNeedle = true\n"), 0o644); err != nil {
		t.Fatalf("failed to write code file: %v", err)
	}

	rec := requestProjectSearchMode(t, server, projectID, "onlyContentNeedle", "files")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}

	var response ProjectSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if len(response.ContentMatches) != 0 {
		t.Fatalf("file-only project search should not return content matches: %+v", response.ContentMatches)
	}
}

func newProjectFileTestServer(t *testing.T) (*Server, string, string) {
	t.Helper()

	dataDir := t.TempDir()
	projectDir := t.TempDir()

	store, err := storage.NewSQLiteStore(dataDir)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	if err := store.SaveSettings(map[string]string{filesearch.IndexingEnabledSettingKey: "true"}); err != nil {
		t.Fatalf("failed to enable file indexing: %v", err)
	}
	t.Cleanup(func() {
		filesearch.SetIndexingEnabled(false)
		if err := store.Close(); err != nil {
			t.Fatalf("failed to close store: %v", err)
		}
	})

	cfg := config.DefaultConfig()
	cfg.DataPath = dataDir
	cfg.WorkDir = projectDir
	toolManager := tools.NewManager(projectDir)
	sessionManager := session.NewManager(store)
	server := NewServer(cfg, nil, toolManager, sessionManager, store, speechcache.New(0), 0)

	projectID := "project-file-test"
	now := time.Now()

	folder := projectDir
	if err := store.SaveProject(&storage.Project{
		ID:        projectID,
		Name:      "Project File Test",
		Folder:    &folder,
		Settings:  map[string]string{filesearch.ProjectIndexingEnabledSettingKey: "true"},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	return server, projectID, projectDir
}

func requestProjectSearch(t *testing.T, server *Server, projectID string, query string) *httptest.ResponseRecorder {
	t.Helper()

	target := "/projects/search?projectID=" + url.QueryEscape(projectID) + "&query=" + url.QueryEscape(query)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	return rec
}

func requestProjectSearchMode(t *testing.T, server *Server, projectID string, query string, mode string) *httptest.ResponseRecorder {
	t.Helper()

	target := "/projects/search?projectID=" + url.QueryEscape(projectID) + "&query=" + url.QueryEscape(query)
	if mode != "" {
		target += "&mode=" + url.QueryEscape(mode)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	return rec
}

func requestProjectFileMove(t *testing.T, server *Server, projectID string, body *bytes.Reader) *httptest.ResponseRecorder {
	t.Helper()

	target := "/projects/file/move?projectID=" + url.QueryEscape(projectID)
	req := httptest.NewRequest(http.MethodPost, target, body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	return rec
}

func requestProjectFile(t *testing.T, server *Server, method string, projectID string, path string, body *bytes.Reader) *httptest.ResponseRecorder {
	t.Helper()

	target := "/projects/file?projectID=" + url.QueryEscape(projectID)
	if path != "" {
		target += "&path=" + url.QueryEscape(path)
	}
	var requestBody *bytes.Reader
	if body == nil {
		requestBody = bytes.NewReader(nil)
	} else {
		requestBody = body
	}
	req := httptest.NewRequest(method, target, requestBody)
	if method == http.MethodPut || method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	return rec
}

func requestProjectFilePreview(t *testing.T, server *Server, projectID string, path string) *httptest.ResponseRecorder {
	t.Helper()

	target := "/projects/" + url.PathEscape(projectID) + "/preview/" + path
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	return rec
}

func requestProjectFileRaw(t *testing.T, server *Server, projectID string, path string) *httptest.ResponseRecorder {
	t.Helper()

	target := "/projects/file/raw?projectID=" + url.QueryEscape(projectID)
	if path != "" {
		target += "&path=" + url.QueryEscape(path)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	server.router.ServeHTTP(rec, req)
	return rec
}
