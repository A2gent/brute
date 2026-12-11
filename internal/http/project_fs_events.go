package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const fsEventsMaxDirs = 200

var fsEventsPollInterval = time.Second

// WHY: polling directory mtimes instead of fsnotify - on macOS kqueue opens a file
// descriptor per file in a watched dir, so an expanded node_modules would cost thousands.
// A directory mtime changes exactly when an entry is created, removed or renamed.
func dirChangeStamp(path string) int64 {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return 0
	}
	return info.ModTime().UnixNano()
}

// handleProjectFsEvents streams "fs_changed" with the watched directories whose entries
// were added, removed or renamed, so the explorer tree refreshes without manual reloads.
func (s *Server) handleProjectFsEvents(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectID"))
	if projectID == "" {
		s.errorResponse(w, http.StatusBadRequest, "projectID is required")
		return
	}
	resolvedRoot, err := s.resolveProjectRootFolder(projectID)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	dirs := r.URL.Query()["dir"]
	if len(dirs) == 0 {
		dirs = []string{""}
	}
	if len(dirs) > fsEventsMaxDirs {
		dirs = dirs[:fsEventsMaxDirs]
	}
	paths := make([]string, len(dirs))
	stamps := make([]int64, len(dirs))
	for i, dir := range dirs {
		resolved, _, err := resolveProjectPath(resolvedRoot, dir)
		if err != nil {
			s.errorResponse(w, http.StatusBadRequest, err.Error())
			return
		}
		paths[i] = resolved
		stamps[i] = dirChangeStamp(resolved)
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.errorResponse(w, http.StatusInternalServerError, "Streaming is not supported by the server")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, ":ok\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	poll := time.NewTicker(fsEventsPollInterval)
	defer poll.Stop()
	for {
		select {
		case <-poll.C:
			changed := []string{}
			for i, path := range paths {
				if stamp := dirChangeStamp(path); stamp != stamps[i] {
					stamps[i] = stamp
					changed = append(changed, dirs[i])
				}
			}
			if len(changed) == 0 {
				continue
			}
			payload, _ := json.Marshal(map[string]any{"type": "fs_changed", "dirs": changed})
			if _, err := fmt.Fprintf(w, "event: fs_changed\ndata: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ":heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}
