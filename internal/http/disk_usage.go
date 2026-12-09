package http

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	diskUsageStatusIdle    = "idle"
	diskUsageStatusRunning = "running"
	diskUsageStatusDone    = "done"
	diskUsageStatusError   = "error"
	diskUsageCacheFile     = "disk_usage_cache.json"
	diskUsageScanTimeout   = 30 * time.Minute
)

type diskNode struct {
	Name     string      `json:"name"`
	Kind     string      `json:"kind"`
	Size     int64       `json:"size"`
	Files    int64       `json:"files"`
	Children []*diskNode `json:"children,omitempty"`
}

func (n *diskNode) MarshalJSON() ([]byte, error) {
	type plain diskNode
	if n.Kind == "dir" && len(n.Children) == 0 {
		cp := *n
		cp.Children = []*diskNode{}
		return json.Marshal(struct {
			*plain
			Children []*diskNode `json:"children"`
		}{(*plain)(&cp), cp.Children})
	}
	return json.Marshal((*plain)(n))
}

type largeFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type diskUsageState struct {
	Status       string      `json:"status"`
	Path         string      `json:"path"`
	StartedAt    string      `json:"started_at"`
	FinishedAt   string      `json:"finished_at"`
	DurationMs   int64       `json:"duration_ms"`
	FilesScanned int64       `json:"files_scanned"`
	BytesScanned int64       `json:"bytes_scanned"`
	Error        string      `json:"error"`
	Root         *diskNode   `json:"root"`
	LargestFiles []largeFile `json:"largest_files"`
}

type scanProgress struct {
	files atomic.Int64
	bytes atomic.Int64
}

type diskScanOptions struct {
	minKeepSize int64
	maxChildren int
	maxDepth    int
	topFiles    int
	workers     int
}

func defaultDiskScanOptions() diskScanOptions {
	return diskScanOptions{minKeepSize: 1 << 20, maxChildren: 60, maxDepth: 12, topFiles: 30, workers: runtime.NumCPU() * 2}
}

type scanDir struct {
	name       string
	size       int64
	files      int64
	subdirs    []*scanDir
	bigFiles   []largeFile
	smallSize  int64
	smallCount int64
}

type largeFileHeap []largeFile

func (h largeFileHeap) Len() int           { return len(h) }
func (h largeFileHeap) Less(i, j int) bool { return h[i].Size < h[j].Size }
func (h largeFileHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *largeFileHeap) Push(x any)        { *h = append(*h, x.(largeFile)) }
func (h *largeFileHeap) Pop() any {
	old := *h
	item := old[len(old)-1]
	*h = old[:len(old)-1]
	return item
}

type diskScanner struct {
	ctx      context.Context
	opts     diskScanOptions
	progress *scanProgress
	rootDev  uint64
	checkDev bool
	sem      chan struct{}
	wg       sync.WaitGroup
	topMu    sync.Mutex
	top      largeFileHeap
	topMin   atomic.Int64
	linksMu  sync.Mutex
	links    map[[2]uint64]struct{}
}

func (sc *diskScanner) firstLinkSeen(info os.FileInfo) bool {
	key, linked := hardlinkKey(info)
	if !linked {
		return true
	}
	sc.linksMu.Lock()
	defer sc.linksMu.Unlock()
	if _, seen := sc.links[key]; seen {
		return false
	}
	sc.links[key] = struct{}{}
	return true
}

func scanDiskUsage(ctx context.Context, root string, progress *scanProgress) (*diskNode, []largeFile, error) {
	return scanDiskUsageWithOptions(ctx, root, progress, defaultDiskScanOptions())
}

func scanDiskUsageWithOptions(ctx context.Context, root string, progress *scanProgress, opts diskScanOptions) (*diskNode, []largeFile, error) {
	if progress == nil {
		progress = &scanProgress{}
	}
	if opts.workers < 1 {
		opts.workers = 1
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("%s is not a directory", root)
	}
	f, err := os.Open(root)
	if err != nil {
		return nil, nil, err
	}
	f.Close()
	sc := &diskScanner{ctx: ctx, opts: opts, progress: progress, sem: make(chan struct{}, opts.workers), links: map[[2]uint64]struct{}{}}
	_, sc.rootDev, sc.checkDev = fileDiskInfo(info)
	sc.topMin.Store(-1)

	tree := &scanDir{name: root}
	sc.walk(tree, root)
	sc.wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	sumScanDir(tree)
	threshold := opts.minKeepSize
	if t := tree.size / 1000; t > threshold {
		threshold = t
	}
	node := pruneScanDir(tree, 0, threshold, opts)

	largest := make([]largeFile, len(sc.top))
	copy(largest, sc.top)
	sort.Slice(largest, func(i, j int) bool { return largest[i].Size > largest[j].Size })
	return node, largest, nil
}

func (sc *diskScanner) walk(dir *scanDir, path string) {
	if sc.ctx.Err() != nil {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	entries, _ := f.ReadDir(-1)
	f.Close()

	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		size, dev, hasDev := fileDiskInfo(info)
		if info.IsDir() {
			if sc.checkDev && hasDev && dev != sc.rootDev {
				continue
			}
			dir.subdirs = append(dir.subdirs, &scanDir{name: entry.Name()})
			continue
		}
		if !info.Mode().IsRegular() || !sc.firstLinkSeen(info) {
			continue
		}
		sc.progress.files.Add(1)
		sc.progress.bytes.Add(size)
		dir.files++
		if size >= sc.opts.minKeepSize {
			dir.bigFiles = append(dir.bigFiles, largeFile{Path: entry.Name(), Size: size})
		} else {
			dir.smallSize += size
			dir.smallCount++
		}
		sc.offerLargest(filepath.Join(path, entry.Name()), size)
	}
	entries = nil

	for _, sub := range dir.subdirs {
		childPath := filepath.Join(path, sub.name)
		select {
		case sc.sem <- struct{}{}:
			sc.wg.Add(1)
			go func() {
				defer sc.wg.Done()
				defer func() { <-sc.sem }()
				sc.walk(sub, childPath)
			}()
		default:
			sc.walk(sub, childPath)
		}
	}
}

func (sc *diskScanner) offerLargest(path string, size int64) {
	if sc.opts.topFiles <= 0 || size <= 0 {
		return
	}
	if min := sc.topMin.Load(); min >= 0 && size <= min {
		return
	}
	sc.topMu.Lock()
	defer sc.topMu.Unlock()
	if len(sc.top) < sc.opts.topFiles {
		heap.Push(&sc.top, largeFile{Path: path, Size: size})
	} else if size > sc.top[0].Size {
		sc.top[0] = largeFile{Path: path, Size: size}
		heap.Fix(&sc.top, 0)
	}
	if len(sc.top) == sc.opts.topFiles {
		sc.topMin.Store(sc.top[0].Size)
	}
}

func sumScanDir(dir *scanDir) {
	dir.size = dir.smallSize
	for _, f := range dir.bigFiles {
		dir.size += f.Size
	}
	for _, sub := range dir.subdirs {
		sumScanDir(sub)
		dir.size += sub.size
		dir.files += sub.files
	}
}

func pruneScanDir(dir *scanDir, depth int, threshold int64, opts diskScanOptions) *diskNode {
	node := &diskNode{Name: dir.name, Kind: "dir", Size: dir.size, Files: dir.files}

	type candidate struct {
		dir  *scanDir
		file *largeFile
		size int64
	}
	candidates := make([]candidate, 0, len(dir.subdirs)+len(dir.bigFiles))
	for _, sub := range dir.subdirs {
		candidates = append(candidates, candidate{dir: sub, size: sub.size})
	}
	for i := range dir.bigFiles {
		candidates = append(candidates, candidate{file: &dir.bigFiles[i], size: dir.bigFiles[i].Size})
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].size > candidates[j].size })

	otherSize, otherCount := dir.smallSize, dir.smallCount
	for _, c := range candidates {
		keep := depth < opts.maxDepth && c.size >= threshold && len(node.Children) < opts.maxChildren
		if !keep {
			otherSize += c.size
			otherCount++
			continue
		}
		if c.dir != nil {
			node.Children = append(node.Children, pruneScanDir(c.dir, depth+1, threshold, opts))
		} else {
			node.Children = append(node.Children, &diskNode{Name: c.file.Path, Kind: "file", Size: c.size})
		}
	}
	if otherSize > 0 {
		node.Children = append(node.Children, &diskNode{Name: fmt.Sprintf("%d smaller items", otherCount), Kind: "other", Size: otherSize})
		sort.SliceStable(node.Children, func(i, j int) bool { return node.Children[i].Size > node.Children[j].Size })
	}
	return node
}

type diskUsageManager struct {
	mu       sync.Mutex
	state    diskUsageState
	loaded   bool
	progress *scanProgress
	opts     *diskScanOptions
}

var (
	globalDiskUsage = &diskUsageManager{}
	pathDiskUsageMu sync.Mutex
	pathDiskUsage   = map[string]*diskUsageManager{}
)

// Folder scans (e.g. a project) keep their own state so they never replace the whole-device scan.
func diskUsageManagerFor(path string) *diskUsageManager {
	if path == "" {
		return globalDiskUsage
	}
	pathDiskUsageMu.Lock()
	defer pathDiskUsageMu.Unlock()
	m, ok := pathDiskUsage[path]
	if !ok {
		opts := defaultDiskScanOptions()
		opts.minKeepSize = 64 << 10
		m = &diskUsageManager{opts: &opts}
		pathDiskUsage[path] = m
	}
	return m
}

func diskUsageCachePath(dataPath, path string) string {
	if strings.TrimSpace(dataPath) == "" {
		return ""
	}
	if path == "" {
		return filepath.Join(dataPath, diskUsageCacheFile)
	}
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(dataPath, "disk_usage_cache_"+hex.EncodeToString(sum[:8])+".json")
}

func (m *diskUsageManager) ensureLoadedLocked(cachePath string) {
	if m.loaded {
		return
	}
	m.loaded = true
	m.state = diskUsageState{Status: diskUsageStatusIdle}
	if cachePath == "" {
		return
	}
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return
	}
	var cached diskUsageState
	if json.Unmarshal(data, &cached) != nil || cached.Root == nil || cached.Root.Kind != "dir" || cached.Root.Name == "" {
		return
	}
	cached.Status = diskUsageStatusDone
	cached.Error = ""
	m.state = cached
}

func (m *diskUsageManager) snapshot(cachePath string) diskUsageState {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked(cachePath)
	return m.snapshotLocked()
}

func (m *diskUsageManager) snapshotLocked() diskUsageState {
	out := m.state
	if out.Status == diskUsageStatusRunning && m.progress != nil {
		out.FilesScanned = m.progress.files.Load()
		out.BytesScanned = m.progress.bytes.Load()
	}
	if out.LargestFiles == nil {
		out.LargestFiles = []largeFile{}
	}
	return out
}

func (m *diskUsageManager) start(root, cachePath string) diskUsageState {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked(cachePath)
	if m.state.Status == diskUsageStatusRunning {
		return m.snapshotLocked()
	}
	progress := &scanProgress{}
	started := time.Now()
	m.progress = progress
	m.state.Status = diskUsageStatusRunning
	m.state.Path = root
	m.state.StartedAt = started.UTC().Format(time.RFC3339Nano)
	m.state.Error = ""
	go m.run(root, cachePath, progress, started)
	return m.snapshotLocked()
}

func (m *diskUsageManager) run(root, cachePath string, progress *scanProgress, started time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), diskUsageScanTimeout)
	defer cancel()
	opts := defaultDiskScanOptions()
	if m.opts != nil {
		opts = *m.opts
	}
	node, largest, err := scanDiskUsageWithOptions(ctx, root, progress, opts)
	finished := time.Now()

	m.mu.Lock()
	m.state.FilesScanned = progress.files.Load()
	m.state.BytesScanned = progress.bytes.Load()
	m.progress = nil
	if err != nil {
		m.state.Status = diskUsageStatusError
		m.state.Error = err.Error()
		if m.state.Root != nil && m.state.Root.Name != root {
			m.state.Root, m.state.LargestFiles, m.state.FinishedAt, m.state.DurationMs = nil, nil, "", 0
		}
		m.mu.Unlock()
		return
	}
	m.state.Status = diskUsageStatusDone
	m.state.FinishedAt = finished.UTC().Format(time.RFC3339Nano)
	m.state.DurationMs = finished.Sub(started).Milliseconds()
	m.state.Root = node
	m.state.LargestFiles = largest
	data, marshalErr := json.Marshal(m.state)
	m.mu.Unlock()
	if cachePath != "" && marshalErr == nil {
		writeFileAtomic(cachePath, data)
	}
}

func writeFileAtomic(path string, data []byte) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil || os.Rename(tmp.Name(), path) != nil {
		os.Remove(tmp.Name())
	}
}

const darwinDataVolume = "/System/Volumes/Data"

func defaultDiskUsageRoot() string {
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat(darwinDataVolume); err == nil && info.IsDir() {
			return darwinDataVolume
		}
		return "/"
	}
	if home, err := os.UserHomeDir(); err == nil {
		if vol := filepath.VolumeName(home); vol != "" {
			return vol + string(filepath.Separator)
		}
	}
	return "/"
}

func (s *Server) diskUsageDataPath() string {
	if s.config == nil {
		return ""
	}
	return s.config.DataPath
}

func (s *Server) handleDiskUsage(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path != "" {
		if !filepath.IsAbs(path) {
			s.errorResponse(w, http.StatusBadRequest, "path must be absolute")
			return
		}
		path = filepath.Clean(path)
	}
	s.jsonResponse(w, http.StatusOK, diskUsageManagerFor(path).snapshot(diskUsageCachePath(s.diskUsageDataPath(), path)))
}

func (s *Server) handleDiskUsageScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			s.errorResponse(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		root := defaultDiskUsageRoot()
		s.jsonResponse(w, http.StatusAccepted, globalDiskUsage.start(root, diskUsageCachePath(s.diskUsageDataPath(), "")))
		return
	}
	if !filepath.IsAbs(path) {
		s.errorResponse(w, http.StatusBadRequest, "path must be absolute")
		return
	}
	path = filepath.Clean(path)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		s.errorResponse(w, http.StatusBadRequest, "path must be an existing directory")
		return
	}
	s.jsonResponse(w, http.StatusAccepted, diskUsageManagerFor(path).start(path, diskUsageCachePath(s.diskUsageDataPath(), path)))
}
