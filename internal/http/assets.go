package http

import (
	"github.com/A2gent/brute/internal/imagefiles"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxImageAssetBytes     = 25 * 1024 * 1024
	maxGeneratedAssetBytes = int64(2 * 1024 * 1024 * 1024)
)

func (s *Server) handleGetImageAsset(w http.ResponseWriter, r *http.Request) {
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		s.errorResponse(w, http.StatusBadRequest, "path query parameter is required")
		return
	}

	if imagefiles.ValidPath(rawPath) {
		if s.sessionManager == nil {
			s.errorResponse(w, http.StatusNotFound, "image storage unavailable")
			return
		}
		if _, err := s.sessionManager.GetSummary(strings.Split(rawPath, "/")[1]); err != nil {
			s.errorResponse(w, http.StatusNotFound, "image session not found")
			return
		}
		root, err := os.OpenRoot(s.sessionManager.ImageRoot())
		if err != nil {
			s.errorResponse(w, http.StatusNotFound, "image storage unavailable")
			return
		}
		defer root.Close()
		f, err := root.Open(rawPath)
		if err != nil {
			s.errorResponse(w, http.StatusNotFound, "image file not found")
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			s.errorResponse(w, http.StatusNotFound, "image file not found")
			return
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "invalid image path")
		return
	}

	info, err := os.Stat(absPath)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "image file not found")
		return
	}
	if info.IsDir() {
		s.errorResponse(w, http.StatusBadRequest, "path points to a directory")
		return
	}
	if info.Size() <= 0 {
		s.errorResponse(w, http.StatusBadRequest, "image file is empty")
		return
	}
	if info.Size() > maxImageAssetBytes {
		s.errorResponse(w, http.StatusBadRequest, "image file is too large")
		return
	}

	content, err := os.ReadFile(absPath)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "failed to read image file")
		return
	}

	contentType := strings.TrimSpace(http.DetectContentType(content))
	if !strings.HasPrefix(contentType, "image/") {
		s.errorResponse(w, http.StatusBadRequest, "file is not a supported image")
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func (s *Server) handleGetGeneratedAsset(w http.ResponseWriter, r *http.Request) {
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		s.errorResponse(w, http.StatusBadRequest, "path query parameter is required")
		return
	}
	if s == nil || s.config == nil || strings.TrimSpace(s.config.DataPath) == "" {
		s.errorResponse(w, http.StatusInternalServerError, "generated asset storage is unavailable")
		return
	}

	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "invalid generated asset path")
		return
	}
	resolvedPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		var ok bool
		resolvedPath, ok = s.resolveDockerWorkspaceGeneratedAsset(absPath)
		if !ok {
			s.errorResponse(w, http.StatusNotFound, "generated asset not found")
			return
		}
	}
	// Question previews may point at any local audio file, same as handleGetImageAsset does for images.
	isAudio := strings.HasPrefix(generatedAssetContentType(resolvedPath), "audio/")
	if !isAudio && !s.generatedAssetPathAllowed(resolvedPath) {
		s.errorResponse(w, http.StatusForbidden, "generated asset path is outside the generated files folder")
		return
	}

	info, err := os.Stat(resolvedPath)
	if err != nil {
		s.errorResponse(w, http.StatusNotFound, "generated asset not found")
		return
	}
	if info.IsDir() {
		s.errorResponse(w, http.StatusBadRequest, "path points to a directory")
		return
	}
	if info.Size() <= 0 {
		s.errorResponse(w, http.StatusBadRequest, "generated asset is empty")
		return
	}
	if info.Size() > maxGeneratedAssetBytes {
		s.errorResponse(w, http.StatusRequestEntityTooLarge, "generated asset is too large")
		return
	}

	contentType := generatedAssetContentType(absPath)
	filename := strings.ReplaceAll(filepath.Base(absPath), `"`, "")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `inline; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, resolvedPath)
}

// Go's mime table lacks audio, video containers and .glb on some hosts; browsers refuse to play
// media served as application/octet-stream because of nosniff.
func generatedAssetContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".glb":
		return "model/gltf-binary"
	case ".wav":
		return "audio/wav"
	case ".mp3":
		return "audio/mpeg"
	case ".m4a":
		return "audio/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".flac":
		return "audio/flac"
	}
	if contentType := strings.TrimSpace(mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))); contentType != "" {
		return contentType
	}
	return "application/octet-stream"
}

func (s *Server) generatedAssetRoots() []string {
	roots := []string{filepath.Join(strings.TrimSpace(s.config.DataPath), "generated")}
	if workDir := strings.TrimSpace(s.config.WorkDir); workDir != "" {
		roots = append(roots, filepath.Join(workDir, "generated"))
	}
	if s.store != nil {
		if projects, err := s.store.ListProjects(); err == nil {
			for _, project := range projects {
				if project != nil && project.Folder != nil && strings.TrimSpace(*project.Folder) != "" {
					roots = append(roots, filepath.Join(strings.TrimSpace(*project.Folder), "generated"))
				}
			}
		}
	}
	return roots
}

func (s *Server) generatedAssetPathAllowed(candidate string) bool {
	for _, root := range s.generatedAssetRoots() {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(absRoot)
		if err == nil && pathWithinRoot(resolvedRoot, candidate) {
			return true
		}
	}
	return false
}

func pathWithinRoot(root, candidate string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (s *Server) resolveDockerWorkspaceGeneratedAsset(candidate string) (string, bool) {
	workspaceRoot := filepath.Clean(filepath.Join(string(filepath.Separator), "workspace", "generated"))
	rel, err := filepath.Rel(workspaceRoot, filepath.Clean(candidate))
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}

	matches := map[string]struct{}{}
	for _, root := range s.generatedAssetRoots() {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(absRoot)
		if err != nil {
			continue
		}
		resolvedCandidate, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, rel))
		if err != nil || !pathWithinRoot(resolvedRoot, resolvedCandidate) {
			continue
		}
		matches[resolvedCandidate] = struct{}{}
	}
	if len(matches) != 1 {
		return "", false
	}
	for match := range matches {
		return match, true
	}
	return "", false
}
