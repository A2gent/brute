// cloud_sync.go stores prompts, global agents and skills in the owner's
// a2gent.net account so they can be restored or shared between machines.
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/cloudsync"
	"github.com/A2gent/brute/internal/logging"
	"github.com/go-chi/chi/v5"
)

const cloudItemsPath = "/agents/me/config-items"

var cloudContentClient = &http.Client{Timeout: 2 * time.Minute}

type cloudManifestItem struct {
	cloudRef
	Name      string    `json:"name"`
	Hash      string    `json:"hash"`
	Size      int64     `json:"size"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

type cloudSyncItem struct {
	cloudRef
	Name      string     `json:"name"`
	Group     string     `json:"group,omitempty"`
	State     string     `json:"state"`
	Size      int64      `json:"size"`
	CloudHash string     `json:"cloud_hash,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
}

type cloudSyncStatus struct {
	Connected   bool            `json:"connected"`
	Error       string          `json:"error,omitempty"`
	RegistryURL string          `json:"registry_url,omitempty"`
	Account     string          `json:"account,omitempty"`
	Items       []cloudSyncItem `json:"items"`
}

type cloudSyncResult struct {
	cloudRef
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (s *Server) registerCloudSyncRoutes(r chi.Router) {
	r.Route("/cloud-sync", func(r chi.Router) {
		r.Use(s.cloudSyncTrustedOrigin)
		r.Get("/", s.handleCloudSyncStatus)
		r.Get("/files", s.handleCloudSyncFiles)
		r.Post("/push", s.cloudSyncAction(s.pushCloudEntity))
		r.Post("/pull", s.cloudSyncAction(s.pullCloudEntity))
		r.Post("/delete", s.cloudSyncAction(s.deleteCloudEntity))
	})
}

// WHY: under the default "*" CORS policy any open website could otherwise
// install cloud agents here or erase the cloud copies. Unlike the vault, remote
// devices stay allowed because Caesar can control another machine's Brute.
func (s *Server) cloudSyncTrustedOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.browserOriginAllowed(r) && r.Header.Get("Origin") != "https://my.a2gent.net" {
			s.errorResponse(w, http.StatusForbidden, "Cloud sync is only available to Caesar")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) fetchCloudManifest(ctx context.Context) (map[cloudRef]cloudManifestItem, error) {
	var response struct {
		Items []cloudManifestItem `json:"items"`
	}
	if err := s.squareRequest(ctx, http.MethodGet, cloudItemsPath, nil, &response); err != nil {
		return nil, err
	}
	manifest := make(map[cloudRef]cloudManifestItem, len(response.Items))
	for _, item := range response.Items {
		manifest[item.cloudRef] = item
	}
	return manifest, nil
}

func (s *Server) cloudContentRequest(ctx context.Context, method string, query url.Values, body []byte) ([]byte, error) {
	settings, err := s.store.GetSettings()
	if err != nil {
		return nil, err
	}
	registryURL, apiKey, err := s.resolveA2ARegistryConnection(settings)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, registryURL+cloudItemsPath+"/content?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := cloudContentClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloud request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, cloudsync.MaxPackedBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &failure)
		return nil, errors.New(firstNonEmpty(failure.Error, "cloud returned "+resp.Status))
	}
	return raw, nil
}

func (s *Server) loadCloudBases() (*cloudsync.Bases, error) {
	account := s.localDockerAgentRegistryDefaults()
	return cloudsync.LoadBases(filepath.Join(s.config.DataPath, "cloud-sync.json"), account.RegistryURL+"|"+strings.ToLower(account.OwnerEmail))
}

// cloudItem describes one entity, or returns nil when it exists on neither side.
func cloudItem(entity *cloudEntity, remote cloudManifestItem, bases *cloudsync.Bases) (*cloudSyncItem, error) {
	files, size, err := entity.read()
	item := &cloudSyncItem{cloudRef: entity.cloudRef, Name: entity.Name, Group: entity.Group, Size: size}
	if remote.Hash != "" {
		item.UpdatedAt, item.UpdatedBy, item.CloudHash = &remote.UpdatedAt, remote.UpdatedBy, remote.Hash
	}
	if errors.Is(err, cloudsync.ErrTooLarge) {
		item.State = cloudsync.StateTooLarge
		return item, nil
	}
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		entity.Hash = files.Hash()
	} else if remote.Hash == "" {
		return nil, nil
	} else {
		item.Size, item.Name = remote.Size, firstNonEmpty(remote.Name, entity.Name)
	}
	item.State = cloudsync.Compare(entity.Hash, remote.Hash, bases.Get(entity.Kind, entity.Key))
	return item, nil
}

func (s *Server) handleCloudSyncStatus(w http.ResponseWriter, r *http.Request) {
	s.cloudSyncMu.Lock()
	defer s.cloudSyncMu.Unlock()
	catalog, err := s.loadCloudCatalog()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	bases, err := s.loadCloudBases()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "Failed to read cloud sync state: "+err.Error())
		return
	}
	account := s.localDockerAgentRegistryDefaults()
	status := cloudSyncStatus{Connected: true, RegistryURL: account.RegistryURL, Account: account.OwnerEmail, Items: []cloudSyncItem{}}
	manifest, err := s.fetchCloudManifest(r.Context())
	if err != nil {
		status.Connected, status.Error = false, err.Error()
	}

	refs := catalog.refs()
	known := make(map[cloudRef]bool, len(refs))
	for _, ref := range refs {
		known[ref] = true
	}
	cloudOnly := []cloudRef{}
	for ref := range manifest {
		if !known[ref] {
			cloudOnly = append(cloudOnly, ref)
		}
	}
	sort.Slice(cloudOnly, func(i, j int) bool { return cloudOnly[i].Key < cloudOnly[j].Key })
	for _, ref := range append(refs, cloudOnly...) {
		entity, err := catalog.entity(ref)
		if err != nil {
			logging.Warn("Cloud sync skips %s %s: %v", ref.Kind, ref.Key, err)
			continue
		}
		item, err := cloudItem(entity, manifest[ref], bases)
		if err != nil {
			logging.Warn("Cloud sync cannot read %s %s: %v", ref.Kind, ref.Key, err)
			continue
		}
		if item == nil {
			continue
		}
		if item.State == cloudsync.StateSynced {
			if err := bases.Set(ref.Kind, ref.Key, entity.Hash); err != nil {
				logging.Warn("Failed to save cloud sync state: %v", err)
			}
		}
		status.Items = append(status.Items, *item)
	}
	s.jsonResponse(w, http.StatusOK, status)
}

type cloudOperation struct {
	entity *cloudEntity
	remote cloudManifestItem
	state  string
	force  bool
	bases  *cloudsync.Bases
}

func (s *Server) cloudSyncAction(run func(context.Context, cloudOperation) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Items []struct {
				cloudRef
				CloudHash string `json:"cloud_hash"`
			} `json:"items"`
			Force bool `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
			return
		}
		s.cloudSyncMu.Lock()
		defer s.cloudSyncMu.Unlock()
		bases, err := s.loadCloudBases()
		if err != nil {
			s.errorResponse(w, http.StatusInternalServerError, "Failed to read cloud sync state: "+err.Error())
			return
		}
		manifest, err := s.fetchCloudManifest(r.Context())
		if err != nil {
			s.errorResponse(w, http.StatusBadGateway, err.Error())
			return
		}
		// WHY: an agent's skills are installed into its folder, so agents go first.
		order := map[string]int{cloudKindPrompt: 0, cloudKindAgent: 1, cloudKindSkill: 2}
		sort.SliceStable(req.Items, func(i, j int) bool { return order[req.Items[i].Kind] < order[req.Items[j].Kind] })

		results := make([]cloudSyncResult, 0, len(req.Items))
		var catalog *cloudCatalog
		loadedFor := ""
		for _, target := range req.Items {
			ref := target.cloudRef
			if catalog == nil || loadedFor != ref.Kind {
				if catalog, err = s.loadCloudCatalog(); err != nil {
					s.errorResponse(w, http.StatusInternalServerError, err.Error())
					return
				}
				loadedFor = ref.Kind
			}
			result := cloudSyncResult{cloudRef: ref, OK: true}
			// WHY: the user confirmed the cloud version shown in the list and preview, not a newer one.
			if target.CloudHash != "" && target.CloudHash != manifest[ref].Hash {
				result.OK, result.Error = false, "cloud copy changed, refresh and retry"
			} else if err := s.runCloudOperation(r.Context(), catalog, ref, manifest[ref], req.Force, bases, run); err != nil {
				result.OK, result.Error = false, err.Error()
			}
			results = append(results, result)
		}
		s.jsonResponse(w, http.StatusOK, map[string]any{"results": results})
	}
}

func (s *Server) runCloudOperation(ctx context.Context, catalog *cloudCatalog, ref cloudRef, remote cloudManifestItem, force bool, bases *cloudsync.Bases, run func(context.Context, cloudOperation) error) error {
	entity, err := catalog.entity(ref)
	if err != nil {
		return err
	}
	item, err := cloudItem(entity, remote, bases)
	if err != nil {
		return err
	}
	if item == nil {
		return errors.New("not found")
	}
	return run(ctx, cloudOperation{entity: entity, remote: remote, state: item.State, force: force, bases: bases})
}

func (s *Server) pushCloudEntity(ctx context.Context, op cloudOperation) error {
	switch op.state {
	case cloudsync.StateSynced:
		return nil
	case cloudsync.StateCloudOnly:
		return errors.New("does not exist on this machine")
	case cloudsync.StateTooLarge:
		return cloudsync.ErrTooLarge
	case cloudsync.StateCloudChanged, cloudsync.StateConflict:
		if !op.force {
			return errors.New("cloud copy has newer changes")
		}
	}
	files, _, err := op.entity.read()
	if err != nil {
		return err
	}
	packed, err := cloudsync.Pack(files)
	if err != nil {
		return err
	}
	if len(packed) > cloudsync.MaxPackedBytes {
		return fmt.Errorf("larger than %d MB compressed", cloudsync.MaxPackedBytes>>20)
	}
	hash := files.Hash()
	if _, err := s.cloudContentRequest(ctx, http.MethodPut, url.Values{
		"kind": {op.entity.Kind}, "key": {op.entity.Key}, "name": {op.entity.Name}, "hash": {hash}, "expected_hash": {op.remote.Hash},
	}, packed); err != nil {
		return err
	}
	return op.bases.Set(op.entity.Kind, op.entity.Key, hash)
}

func (s *Server) downloadCloudFiles(ctx context.Context, remote cloudManifestItem) (cloudsync.Files, error) {
	packed, err := s.cloudContentRequest(ctx, http.MethodGet, url.Values{"kind": {remote.Kind}, "key": {remote.Key}}, nil)
	if err != nil {
		return nil, err
	}
	files, err := cloudsync.Unpack(packed)
	if err != nil {
		return nil, err
	}
	if files.Hash() != remote.Hash {
		return nil, errors.New("cloud copy changed during download, refresh and retry")
	}
	return files, nil
}

func (s *Server) pullCloudEntity(ctx context.Context, op cloudOperation) error {
	switch op.state {
	case cloudsync.StateSynced:
		return nil
	case cloudsync.StateLocalOnly:
		return errors.New("does not exist in the cloud")
	case cloudsync.StateTooLarge:
		return cloudsync.ErrTooLarge
	case cloudsync.StateLocalChanged, cloudsync.StateConflict:
		if !op.force {
			return errors.New("local copy has newer changes")
		}
	}
	files, err := s.downloadCloudFiles(ctx, op.remote)
	if err != nil {
		return err
	}
	current, _, err := op.entity.read()
	if err != nil {
		return err
	}
	if err := s.backupCloudEntity(op.entity.cloudRef, current); err != nil {
		return fmt.Errorf("failed to back up local copy: %w", err)
	}
	if err := op.entity.apply(ctx, files); err != nil {
		return err
	}
	return op.bases.Set(op.entity.Kind, op.entity.Key, op.remote.Hash)
}

func (s *Server) deleteCloudEntity(ctx context.Context, op cloudOperation) error {
	if op.remote.Hash == "" {
		return nil
	}
	if _, err := s.cloudContentRequest(ctx, http.MethodDelete, url.Values{"kind": {op.entity.Kind}, "key": {op.entity.Key}}, nil); err != nil {
		return err
	}
	return op.bases.Set(op.entity.Kind, op.entity.Key, "")
}
