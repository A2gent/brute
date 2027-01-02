package http

import (
	"bytes"
	"fmt"
	"mime"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxProjectEditableFileBytes = 512 * 1024

const maxProjectOpenableFileBytes = 8 * 1024 * 1024

const maxProjectEditableFileLines = 20000

// Design artifacts embed their images, and Caesar saves user notes into the same HTML file.
func maxProjectSaveBytes(name string) int {
	if isHTMLFile(name) {
		return maxProjectOpenableFileBytes
	}
	return maxProjectEditableFileBytes
}

func isPDFFile(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".pdf")
}

func isGLBFile(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".glb")
}

func isHTMLFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".html" || ext == ".htm"
}

// projectHTMLPreviewCSP keeps previewed HTML off the API origin while still running its scripts.
const projectHTMLPreviewCSP = "sandbox allow-scripts"

func projectPreviewContentType(name string) string {
	if isGLBFile(name) {
		return "model/gltf-binary"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	}
	if contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); contentType != "" {
		return contentType
	}
	return "application/octet-stream"
}

func isProjectRawPreviewFile(name string) bool {
	return isPDFFile(name) || isProjectBrowserImageFile(name) || isGLBFile(name) || isHTMLFile(name) || isProjectBrowserVideoFile(name) || isProjectBrowserAudioFile(name)
}

// Only containers browsers can play natively; http.ServeFile handles Range requests for seeking.
func isProjectBrowserVideoFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".m4v", ".mov", ".webm", ".ogv":
		return true
	default:
		return false
	}
}

func isProjectBrowserAudioFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".aac", ".flac", ".m4a", ".mp3", ".oga", ".ogg", ".opus", ".wav":
		return true
	default:
		return false
	}
}

func isProjectBrowserImageFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".apng", ".avif", ".bmp", ".gif", ".ico", ".jpeg", ".jpg", ".png", ".svg", ".webp":
		return true
	default:
		return false
	}
}

func projectRawPreviewContentType(name string) string {
	if isHTMLFile(name) {
		return "text/html; charset=utf-8"
	}
	if isPDFFile(name) {
		return "application/pdf"
	}
	if isGLBFile(name) {
		// Go's mime table does not know .glb; browsers need this type for the model loader.
		return "model/gltf-binary"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".ogg", ".oga", ".opus":
		return "audio/ogg"
	case ".m4a":
		return "audio/mp4"
	case ".aac":
		return "audio/aac"
	case ".flac":
		return "audio/flac"
	}
	if contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); contentType != "" {
		return contentType
	}
	return "application/octet-stream"
}

func isProjectEditableFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return !isProjectBlockedMediaFileExtension(ext)
}

func isProjectBlockedMediaFileExtension(ext string) bool {
	switch ext {
	case ".avif", ".bmp", ".gif", ".heic", ".heif", ".ico", ".jpeg", ".jpg", ".png", ".svg", ".svgz", ".tif", ".tiff", ".webp":
		return true
	case ".3g2", ".3gp", ".avi", ".flv", ".m4v", ".mkv", ".mov", ".mp4", ".mpeg", ".mpg", ".ogv", ".webm", ".wmv":
		return true
	case ".aac", ".flac", ".m4a", ".mp3", ".oga", ".ogg", ".opus", ".wav":
		return true
	default:
		return false
	}
}

func validateProjectFileContent(content []byte, action string, maxBytes int) error {
	if len(content) > maxBytes {
		return fmt.Errorf("File is too large to %s (max %d KiB)", action, maxBytes/1024)
	}
	if bytes.Contains(content, []byte{0}) || !utf8.Valid(content) {
		return fmt.Errorf("File must be UTF-8 text to %s", action)
	}
	if countProjectFileLines(content) > maxProjectEditableFileLines {
		return fmt.Errorf("File has too many lines to %s (max 20,000 lines)", action)
	}
	return nil
}

func countProjectFileLines(content []byte) int {
	if len(content) == 0 {
		return 0
	}
	lineCount := bytes.Count(content, []byte{'\n'})
	if content[len(content)-1] != '\n' {
		lineCount++
	}
	return lineCount
}
