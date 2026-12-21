package http

import (
	"bytes"
	"net/http"
	"sort"
	"unicode/utf8"

	"github.com/A2gent/brute/internal/cloudsync"
)

const maxCloudPreviewFileBytes = 512 << 10

// cloudSyncFile compares one file of an item on both sides. Change is what a
// download would do to the local file. Contents are omitted for binary and
// huge files, and the cloud one also when it equals the local one.
type cloudSyncFile struct {
	Path   string  `json:"path"`
	Size   int     `json:"size"`
	Change string  `json:"change,omitempty"`
	Local  *string `json:"local,omitempty"`
	Cloud  *string `json:"cloud,omitempty"`
}

func (s *Server) handleCloudSyncFiles(w http.ResponseWriter, r *http.Request) {
	ref := cloudRef{Kind: r.URL.Query().Get("kind"), Key: r.URL.Query().Get("key")}
	s.cloudSyncMu.Lock()
	defer s.cloudSyncMu.Unlock()
	catalog, err := s.loadCloudCatalog()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	entity, err := catalog.entity(ref)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	local, _, err := entity.read()
	if err != nil {
		s.errorResponse(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	// WHY: reading works offline, but a download preview must never pass local text off as the cloud copy.
	download := r.URL.Query().Get("download") == "1"
	manifest, err := s.fetchCloudManifest(r.Context())
	if err != nil && (download || len(local) == 0) {
		s.errorResponse(w, http.StatusBadGateway, err.Error())
		return
	}
	remote, inCloud := manifest[ref]
	if download && !inCloud {
		s.errorResponse(w, http.StatusNotFound, "does not exist in the cloud")
		return
	}
	cloud := local
	if inCloud && remote.Hash != local.Hash() {
		if cloud, err = s.downloadCloudFiles(r.Context(), remote); err != nil {
			s.errorResponse(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	if len(local) == 0 && len(cloud) == 0 {
		s.errorResponse(w, http.StatusNotFound, "not found")
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]any{"files": compareCloudFiles(local, cloud)})
}

func compareCloudFiles(local, cloud cloudsync.Files) []cloudSyncFile {
	files := []cloudSyncFile{}
	for name, file := range local {
		item := cloudSyncFile{Path: name, Size: len(file.Data), Local: cloudPreviewText(file.Data)}
		if next, ok := cloud[name]; !ok {
			item.Change = "removed"
		} else if !bytes.Equal(file.Data, next.Data) {
			item.Change, item.Size, item.Cloud = "changed", len(next.Data), cloudPreviewText(next.Data)
		}
		files = append(files, item)
	}
	for name, file := range cloud {
		if _, ok := local[name]; !ok {
			files = append(files, cloudSyncFile{Path: name, Change: "added", Size: len(file.Data), Cloud: cloudPreviewText(file.Data)})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

func cloudPreviewText(data []byte) *string {
	if len(data) > maxCloudPreviewFileBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil
	}
	text := string(data)
	return &text
}
