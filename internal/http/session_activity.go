package http

import (
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/session"
)

const sessionActivityParkDelay = 10 * time.Second

type sessionActivityTool struct {
	id       string
	name     string
	sequence int64
}

type sessionActivityEntry struct {
	id              string
	parentID        string
	tools           []sessionActivityTool
	composing       map[string]sessionActivityTool
	nextSequence    int64
	eligibleSince   time.Time
	timer           *time.Timer
	timerGeneration int64
	parked          bool
	toolName        string
	since           time.Time
}

type sessionActivityResult struct {
	slotFreed      bool
	catalogChanged map[string]struct{}
}

func (r *sessionActivityResult) addCatalog(sessionID string) {
	if sessionID == "" {
		return
	}
	if r.catalogChanged == nil {
		r.catalogChanged = make(map[string]struct{})
	}
	r.catalogChanged[sessionID] = struct{}{}
}

func (r *sessionActivityResult) merge(other sessionActivityResult) {
	if other.slotFreed {
		r.slotFreed = true
	}
	for id := range other.catalogChanged {
		r.addCatalog(id)
	}
}

type sessionActivityTracker struct {
	mu       sync.Mutex
	delay    time.Duration
	entries  map[string]*sessionActivityEntry
	onResult func(sessionActivityResult)
}

func newSessionActivityTracker(delay time.Duration) *sessionActivityTracker {
	return &sessionActivityTracker{
		delay:   delay,
		entries: make(map[string]*sessionActivityEntry),
	}
}

func (s *Server) activity() *sessionActivityTracker {
	s.sessionActivityOnce.Do(func() {
		tracker := newSessionActivityTracker(sessionActivityParkDelay)
		tracker.onResult = s.applyActivityResult
		s.sessionActivity = tracker
	})
	return s.sessionActivity
}

func (s *Server) applyActivityResult(res sessionActivityResult) {
	s.applyActivityCatalog(res)
	if res.slotFreed {
		s.notifySessionSlotFreed()
	}
}

func (s *Server) applyActivityCatalog(res sessionActivityResult) {
	for sessionID := range res.catalogChanged {
		if s.sessionManager == nil || sessionID == "" {
			continue
		}
		s.scheduleCatalogUpdate(session.Change{Kind: session.ChangeUpdated, ID: sessionID})
	}
}

func normalizeActivityToolName(name string) string {
	name = strings.TrimSpace(name)
	if !strings.HasPrefix(name, "mcp__") {
		return name
	}
	rest := name[len("mcp__"):]
	if idx := strings.Index(rest, "__"); idx >= 0 {
		return rest[idx+2:]
	}
	return name
}

func isNeverParkActivityTool(name string) bool {
	switch name {
	case "Task", "Agent", "task":
		return true
	}
	return false
}

func isActivityDelegationTool(name string) bool {
	return isDelegationTool(name) || name == "wait_for_agent"
}

func sessionActivityEventRelevant(event ChatStreamEvent) bool {
	switch event.Type {
	case "tool_started", "tool_updated", "tool_input_completed", "tool_output",
		"tool_completed", "tool_executing", "step_completed",
		"assistant_delta", "reasoning_delta", "done", "error":
		return true
	}
	return false
}

func activityToolID(id, name string) string {
	if id = strings.TrimSpace(id); id != "" {
		return id
	}
	return normalizeActivityToolName(name)
}

func (s *Server) activityParentID(sessionID string) string {
	if s == nil {
		return ""
	}
	st := s.concurrencyState()
	st.mu.Lock()
	info, ok := st.info[sessionID]
	st.mu.Unlock()
	if !ok {
		info = s.lookupSlotInfo(sessionID)
	}
	if info.child {
		return info.parentID
	}
	return ""
}

func (s *Server) sessionWaitingPayload(sessionID string, status session.Status) *SessionWaitingPayload {
	if status != session.StatusRunning {
		return nil
	}
	return s.activity().waitingPayload(sessionID)
}

func (s *Server) feedSessionActivity(sessionID string, event ChatStreamEvent) {
	if s == nil || sessionID == "" || !sessionActivityEventRelevant(event) {
		return
	}
	tracker := s.activity()
	parentID := ""
	if !tracker.hasEntry(sessionID) {
		parentID = s.activityParentID(sessionID)
	}
	s.applyActivityResult(tracker.apply(sessionID, event, parentID))
}

func (t *sessionActivityTracker) hasEntry(sessionID string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entries[sessionID] != nil
}

func (t *sessionActivityTracker) apply(sessionID string, event ChatStreamEvent, parentID string) sessionActivityResult {
	if t == nil {
		return sessionActivityResult{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var res sessionActivityResult
	t.applyLocked(sessionID, event, parentID, time.Now(), &res)
	return res
}

func (t *sessionActivityTracker) registerChild(childID, parentID string) sessionActivityResult {
	if t == nil {
		return sessionActivityResult{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var res sessionActivityResult
	if childID == "" || parentID == "" {
		return res
	}
	now := time.Now()
	entry := t.entries[childID]
	if entry == nil {
		entry = newSessionActivityEntry(childID, parentID)
		t.entries[childID] = entry
	} else {
		entry.parentID = parentID
	}
	if parent := t.entries[parentID]; parent != nil {
		t.refreshLocked(parentID, parent, now, &res)
	}
	return res
}

func (t *sessionActivityTracker) drop(sessionID string) sessionActivityResult {
	if t == nil {
		return sessionActivityResult{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dropLocked(sessionID, time.Now())
}

func (t *sessionActivityTracker) dropLocked(sessionID string, now time.Time) sessionActivityResult {
	var res sessionActivityResult
	entry := t.entries[sessionID]
	if entry == nil {
		return res
	}
	delete(t.entries, sessionID)
	t.cancelTimerLocked(entry)
	if entry.parentID != "" {
		res.slotFreed = true
	}
	if entry.parked {
		res.addCatalog(sessionID)
	}
	if entry.parentID != "" {
		if parent := t.entries[entry.parentID]; parent != nil {
			t.refreshLocked(entry.parentID, parent, now, &res)
		}
	}
	return res
}

func (t *sessionActivityTracker) waitingPayload(sessionID string) *SessionWaitingPayload {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.entries[sessionID]
	if !t.selfWaitingLocked(sessionID, entry) {
		return nil
	}
	return &SessionWaitingPayload{
		Tool:  entry.toolName,
		Since: entry.since.UTC().Format(time.RFC3339),
	}
}

func (t *sessionActivityTracker) isWaiting(sessionID string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.selfWaitingLocked(sessionID, t.entries[sessionID])
}

func (t *sessionActivityTracker) waitingTrees(rootIDs []string, knownChildren map[string][]string) map[string]bool {
	out := make(map[string]bool, len(rootIDs))
	if t == nil {
		return out
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, id := range rootIDs {
		visiting := make(map[string]bool)
		if t.treeWaitingLocked(id, knownChildren, visiting) {
			out[id] = true
		}
	}
	return out
}

func (t *sessionActivityTracker) treeWaitingLocked(sessionID string, knownChildren map[string][]string, visiting map[string]bool) bool {
	if visiting[sessionID] {
		return false
	}
	if !t.selfWaitingLocked(sessionID, t.entries[sessionID]) {
		return false
	}
	visiting[sessionID] = true
	defer delete(visiting, sessionID)
	checked := make(map[string]bool)
	for childID, child := range t.entries {
		if childID == sessionID || child.parentID != sessionID {
			continue
		}
		checked[childID] = true
		if !t.treeWaitingLocked(childID, knownChildren, visiting) {
			return false
		}
	}
	for _, childID := range knownChildren[sessionID] {
		if checked[childID] {
			continue
		}
		if !t.treeWaitingLocked(childID, knownChildren, visiting) {
			return false
		}
	}
	return true
}

func (t *sessionActivityTracker) selfWaitingLocked(sessionID string, entry *sessionActivityEntry) bool {
	if entry == nil || !entry.parked || len(entry.tools) == 0 || len(entry.composing) > 0 {
		return false
	}
	for _, tool := range entry.tools {
		if isNeverParkActivityTool(tool.name) {
			return false
		}
		if isActivityDelegationTool(tool.name) && !t.hasLiveChildLocked(sessionID) {
			return false
		}
	}
	return true
}

func (t *sessionActivityTracker) eligibleLocked(sessionID string, entry *sessionActivityEntry) bool {
	if entry == nil || len(entry.tools) == 0 || len(entry.composing) > 0 {
		return false
	}
	delegation := false
	for _, tool := range entry.tools {
		if isNeverParkActivityTool(tool.name) {
			return false
		}
		if isActivityDelegationTool(tool.name) {
			delegation = true
		}
	}
	if delegation && !t.hasLiveChildLocked(sessionID) {
		return false
	}
	return true
}

func (t *sessionActivityTracker) hasLiveChildLocked(sessionID string) bool {
	for childID, child := range t.entries {
		if childID != sessionID && child.parentID == sessionID {
			return true
		}
	}
	return false
}

func (t *sessionActivityTracker) refreshLocked(sessionID string, entry *sessionActivityEntry, now time.Time, res *sessionActivityResult) {
	if !t.eligibleLocked(sessionID, entry) {
		entry.eligibleSince = time.Time{}
		t.cancelTimerLocked(entry)
		if entry.parked {
			t.unparkLocked(sessionID, entry, res)
		}
		return
	}
	if entry.eligibleSince.IsZero() {
		entry.eligibleSince = now
	}
	if entry.parked {
		return
	}
	if entry.timer == nil {
		t.armLocked(sessionID, entry, entry.eligibleSince.Add(t.delay))
	}
}

func (t *sessionActivityTracker) armLocked(sessionID string, entry *sessionActivityEntry, deadline time.Time) {
	entry.timerGeneration++
	gen := entry.timerGeneration
	wait := time.Until(deadline)
	if wait < 0 {
		wait = 0
	}
	entry.timer = time.AfterFunc(wait, func() {
		t.timerFired(sessionID, gen)
	})
}

func (t *sessionActivityTracker) cancelTimerLocked(entry *sessionActivityEntry) {
	entry.timerGeneration++
	if entry.timer != nil {
		entry.timer.Stop()
		entry.timer = nil
	}
}

func (t *sessionActivityTracker) timerFired(sessionID string, gen int64) {
	var res sessionActivityResult
	t.mu.Lock()
	entry := t.entries[sessionID]
	if entry == nil || entry.timerGeneration != gen || entry.parked {
		t.mu.Unlock()
		return
	}
	entry.timer = nil
	now := time.Now()
	if !t.eligibleLocked(sessionID, entry) {
		t.mu.Unlock()
		return
	}
	if entry.eligibleSince.IsZero() {
		entry.eligibleSince = now
	}
	if remaining := entry.eligibleSince.Add(t.delay).Sub(now); remaining > 0 {
		t.armLocked(sessionID, entry, entry.eligibleSince.Add(t.delay))
		t.mu.Unlock()
		return
	}
	entry.parked = true
	entry.toolName = entry.tools[0].name
	entry.since = now
	res.addCatalog(sessionID)
	res.slotFreed = true
	onResult := t.onResult
	t.mu.Unlock()
	if onResult != nil {
		onResult(res)
	}
}

func newSessionActivityEntry(id, parentID string) *sessionActivityEntry {
	return &sessionActivityEntry{
		id:        id,
		parentID:  parentID,
		composing: make(map[string]sessionActivityTool),
	}
}

func (t *sessionActivityTracker) applyLocked(sessionID string, event ChatStreamEvent, parentID string, now time.Time, res *sessionActivityResult) {
	if sessionID == "" {
		return
	}
	entry := t.entries[sessionID]
	switch event.Type {
	case "done", "error":
		if entry != nil {
			res.merge(t.dropLocked(sessionID, now))
		}
		return
	case "tool_started", "tool_updated", "tool_input_completed", "tool_output",
		"tool_completed", "tool_executing", "step_completed",
		"assistant_delta", "reasoning_delta":
	default:
		return
	}
	if entry == nil {
		if event.Type == "tool_updated" || event.Type == "tool_output" || event.Type == "tool_completed" || event.Type == "step_completed" {
			return
		}
		entry = newSessionActivityEntry(sessionID, parentID)
		t.entries[sessionID] = entry
		if parentID != "" {
			if parent := t.entries[parentID]; parent != nil {
				t.refreshLocked(parentID, parent, now, res)
			}
		}
	} else if entry.parentID == "" && parentID != "" {
		entry.parentID = parentID
		if parent := t.entries[parentID]; parent != nil {
			t.refreshLocked(parentID, parent, now, res)
		}
	}

	switch event.Type {
	case "assistant_delta", "reasoning_delta":
		if entry.parked {
			t.unparkLocked(sessionID, entry, res)
		}
		entry.eligibleSince = time.Time{}
		t.cancelTimerLocked(entry)
		t.refreshLocked(sessionID, entry, now, res)
	case "tool_started":
		rt := event.RuntimeTool
		if rt == nil {
			return
		}
		id := activityToolID(rt.ID, rt.Name)
		if id == "" {
			return
		}
		tool := entry.allocateTool(id, rt.Name)
		if strings.TrimSpace(rt.InputJSON) == "" {
			if executingIndex(entry, id) < 0 {
				entry.composing[id] = tool
			}
		} else {
			delete(entry.composing, id)
			entry.addExecuting(tool)
		}
		t.refreshLocked(sessionID, entry, now, res)
	case "tool_updated":
		rt := event.RuntimeTool
		if rt == nil {
			return
		}
		id := activityToolID(rt.ID, rt.Name)
		if id == "" {
			return
		}
		name := normalizeActivityToolName(rt.Name)
		if existing, ok := entry.composing[id]; ok {
			if name != "" && existing.name != name {
				existing.name = name
				entry.composing[id] = existing
				t.refreshLocked(sessionID, entry, now, res)
			}
			return
		}
		for i := range entry.tools {
			if entry.tools[i].id != id {
				continue
			}
			if name != "" && entry.tools[i].name != name {
				entry.tools[i].name = name
				if entry.parked && i == 0 {
					entry.toolName = name
					res.addCatalog(sessionID)
				}
				t.refreshLocked(sessionID, entry, now, res)
			}
			return
		}
	case "tool_input_completed":
		rt := event.RuntimeTool
		if rt == nil {
			return
		}
		id := activityToolID(rt.ID, rt.Name)
		if id == "" {
			return
		}
		tool := entry.allocateTool(id, rt.Name)
		delete(entry.composing, id)
		entry.addExecuting(tool)
		t.refreshLocked(sessionID, entry, now, res)
	case "tool_output":
		result := event.ToolResult
		if result == nil {
			return
		}
		id := activityToolID(result.ToolCallID, result.Name)
		if id == "" {
			return
		}
		t.removeToolLocked(sessionID, entry, id, now, res)
	case "tool_completed":
		if event.RuntimeTool != nil {
			id := activityToolID(event.RuntimeTool.ID, event.RuntimeTool.Name)
			if id == "" {
				return
			}
			t.removeToolLocked(sessionID, entry, id, now, res)
			return
		}
		t.clearToolsLocked(sessionID, entry, now, res)
	case "tool_executing":
		for _, call := range event.ToolCalls {
			id := activityToolID(call.ID, call.Name)
			if id == "" {
				continue
			}
			tool := entry.allocateTool(id, call.Name)
			delete(entry.composing, id)
			entry.addExecuting(tool)
		}
		t.refreshLocked(sessionID, entry, now, res)
	case "step_completed":
		t.clearToolsLocked(sessionID, entry, now, res)
	}
}

func (e *sessionActivityEntry) allocateTool(id, rawName string) sessionActivityTool {
	name := normalizeActivityToolName(rawName)
	if existing, ok := e.composing[id]; ok {
		if name != "" {
			existing.name = name
		}
		e.composing[id] = existing
		return existing
	}
	for i := range e.tools {
		if e.tools[i].id == id {
			if name != "" {
				e.tools[i].name = name
			}
			return e.tools[i]
		}
	}
	e.nextSequence++
	return sessionActivityTool{id: id, name: name, sequence: e.nextSequence}
}

func (e *sessionActivityEntry) addExecuting(tool sessionActivityTool) {
	for i := range e.tools {
		if e.tools[i].id == tool.id {
			e.tools[i] = tool
			return
		}
	}
	idx := len(e.tools)
	for i := range e.tools {
		if e.tools[i].sequence > tool.sequence {
			idx = i
			break
		}
	}
	e.tools = append(e.tools, sessionActivityTool{})
	copy(e.tools[idx+1:], e.tools[idx:])
	e.tools[idx] = tool
}

func executingIndex(entry *sessionActivityEntry, id string) int {
	for i := range entry.tools {
		if entry.tools[i].id == id {
			return i
		}
	}
	return -1
}

func (t *sessionActivityTracker) removeToolLocked(sessionID string, entry *sessionActivityEntry, id string, now time.Time, res *sessionActivityResult) {
	removed := false
	if _, ok := entry.composing[id]; ok {
		delete(entry.composing, id)
		removed = true
	}
	if idx := executingIndex(entry, id); idx >= 0 {
		entry.tools = append(entry.tools[:idx], entry.tools[idx+1:]...)
		removed = true
	}
	if !removed {
		return
	}
	t.refreshLocked(sessionID, entry, now, res)
	if entry.parked && len(entry.tools) > 0 && entry.toolName != entry.tools[0].name {
		entry.toolName = entry.tools[0].name
		res.addCatalog(sessionID)
	}
}

func (t *sessionActivityTracker) clearToolsLocked(sessionID string, entry *sessionActivityEntry, now time.Time, res *sessionActivityResult) {
	entry.tools = nil
	entry.composing = make(map[string]sessionActivityTool)
	t.refreshLocked(sessionID, entry, now, res)
}

func (t *sessionActivityTracker) unparkLocked(sessionID string, entry *sessionActivityEntry, res *sessionActivityResult) {
	if !entry.parked {
		return
	}
	entry.parked = false
	entry.toolName = ""
	entry.since = time.Time{}
	res.addCatalog(sessionID)
}
