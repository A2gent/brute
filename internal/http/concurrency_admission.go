package http

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/A2gent/brute/internal/agent"
	"github.com/A2gent/brute/internal/jobs"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

const (
	concurrencyResumeDebounce = 200 * time.Millisecond
	concurrencyWaitPoll       = 10 * time.Second
)

type sessionSlotInfo struct {
	child                bool
	parentID             string
	projectID            string
	queueName            string
	ignoreResourceLimits bool
}

type concurrencyUsage struct {
	Running         int            `json:"running"`
	Projects        map[string]int `json:"projects"`
	Queues          map[string]int `json:"queues"`
	Waiting         int            `json:"waiting"`
	WaitingProjects map[string]int `json:"waiting_projects"`
	WaitingQueues   map[string]int `json:"waiting_queues"`
}

type concurrencyRuntime struct {
	mu            sync.Mutex
	cfg           *concurrencyConfig
	cfgGeneration uint64
	reserved      map[string]int
	info          map[string]sessionSlotInfo
	waiters       map[string]map[*slotWaiter]struct{}
	wake          chan struct{}
	resumePending atomic.Bool

	sampleMu sync.Mutex
	sample   *resourceReading
	sampler  func() resourceReading
	diskLow  func(dir string) bool

	lowDiskHeld atomic.Bool
}

type slotWaiter struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *Server) concurrencyState() *concurrencyRuntime {
	s.concurrencyOnce.Do(func() {
		s.concurrency = &concurrencyRuntime{
			reserved: make(map[string]int),
			info:     make(map[string]sessionSlotInfo),
			waiters:  make(map[string]map[*slotWaiter]struct{}),
			wake:     make(chan struct{}),
			sampler:  sampleResourceReading,
			diskLow:  agent.LowDiskSpace,
		}
	})
	return s.concurrency
}

func sessionIgnoresResourceLimits(sess *session.Session) bool {
	if sess == nil || sess.Metadata == nil {
		return false
	}
	ignore, _ := sess.Metadata[jobs.SessionIgnoreResourceLimitsKey].(bool)
	return ignore
}

func slotInfoForSession(sess *session.Session) sessionSlotInfo {
	info := sessionSlotInfo{queueName: sessionQueueName(sess), ignoreResourceLimits: sessionIgnoresResourceLimits(sess)}
	// Linked sessions (review cards, continuations) keep a parent only for navigation: no
	// parent awaits them, so they count against limits like any top-level session.
	if sess.ParentID != nil {
		parentID := strings.TrimSpace(*sess.ParentID)
		if parentID != "" && sessionLinkType(sess) == "" {
			info.child = true
			info.parentID = parentID
		}
	}
	if sess.ProjectID != nil {
		info.projectID = strings.TrimSpace(*sess.ProjectID)
	}
	return info
}

func (s *Server) activeRunSessionIDs() []string {
	s.activeRunsMu.Lock()
	defer s.activeRunsMu.Unlock()
	ids := make([]string, 0, len(s.activeRuns))
	for id := range s.activeRuns {
		ids = append(ids, id)
	}
	return ids
}

// usageLocked counts running top-level sessions: active runs plus slots reserved for runs
// that are about to start or run outside the active-run registry.
func (s *Server) usageLocked(st *concurrencyRuntime, cfg concurrencyConfig, exclude string) concurrencyUsage {
	usage := concurrencyUsage{
		Projects:        map[string]int{},
		Queues:          map[string]int{},
		WaitingProjects: map[string]int{},
		WaitingQueues:   map[string]int{},
	}
	ids := make(map[string]struct{}, len(st.reserved))
	for id := range st.reserved {
		ids[id] = struct{}{}
	}
	for _, id := range s.activeRunSessionIDs() {
		ids[id] = struct{}{}
	}
	for id := range st.info {
		if _, live := ids[id]; !live {
			delete(st.info, id)
		}
	}
	infos := make(map[string]sessionSlotInfo, len(ids))
	childByParent := make(map[string][]string)
	for id := range ids {
		if id == exclude {
			continue
		}
		info, ok := st.info[id]
		if !ok {
			info = s.lookupSlotInfo(id)
			st.info[id] = info
		}
		infos[id] = info
		if info.child && info.parentID != "" {
			childByParent[info.parentID] = append(childByParent[info.parentID], id)
		}
	}
	roots := make([]string, 0, len(infos))
	for id, info := range infos {
		if !info.child {
			roots = append(roots, id)
		}
	}
	waitingTrees := s.activity().waitingTrees(roots, childByParent)
	for id, info := range infos {
		if info.child {
			continue
		}
		if waitingTrees[id] {
			usage.Waiting++
			if info.projectID != "" && !cfg.usesNamedQueue(info) {
				usage.WaitingProjects[info.projectID]++
			}
			if info.queueName != "" {
				usage.WaitingQueues[info.queueName]++
			}
			continue
		}
		usage.Running++
		if info.projectID != "" && !cfg.usesNamedQueue(info) {
			usage.Projects[info.projectID]++
		}
		if info.queueName != "" {
			usage.Queues[info.queueName]++
		}
	}
	return usage
}

func (s *Server) lookupSlotInfo(sessionID string) sessionSlotInfo {
	if s.sessionManager == nil {
		return sessionSlotInfo{}
	}
	sess, err := s.sessionManager.GetSummary(sessionID)
	if err != nil || sess == nil {
		return sessionSlotInfo{}
	}
	return slotInfoForSession(sess)
}

func concurrencyWaitingFull(waitingLimit, waiting int) bool {
	return waitingLimit > 0 && waiting >= waitingLimit
}

func concurrencyFreeSlots(limit, waitingLimit, running, waiting int) int {
	if concurrencyWaitingFull(waitingLimit, waiting) {
		return 0
	}
	if limit <= 0 {
		return 0
	}
	return limit - running
}

func concurrencyScopeFull(limit, waitingLimit, running, waiting int) bool {
	if limit > 0 && running >= limit {
		return true
	}
	return concurrencyWaitingFull(waitingLimit, waiting)
}

func admissionBlockReason(info sessionSlotInfo, cfg concurrencyConfig, usage concurrencyUsage, resourceBlock string) string {
	if info.child {
		return ""
	}
	if info.ignoreResourceLimits {
		resourceBlock = ""
	}
	if cfg.MaxSessions > 0 && usage.Running >= cfg.MaxSessions {
		return "global session limit reached"
	}
	if concurrencyWaitingFull(cfg.MaxWaitingSessions, usage.Waiting) {
		return "global waiting session limit reached"
	}
	if queue, ok := cfg.queueConfig(info.queueName); ok {
		if queue.Limit > 0 && usage.Queues[info.queueName] >= queue.Limit {
			return "queue " + info.queueName + " is full"
		}
		if concurrencyWaitingFull(queue.WaitingLimit, usage.WaitingQueues[info.queueName]) {
			return "queue " + info.queueName + " waiting limit reached"
		}
		return resourceBlock
	}
	if info.projectID != "" {
		if limit := cfg.ProjectLimits[info.projectID]; limit > 0 && usage.Projects[info.projectID] >= limit {
			return "project session limit reached"
		}
		if waitingLimit := cfg.ProjectWaitingLimits[info.projectID]; concurrencyWaitingFull(waitingLimit, usage.WaitingProjects[info.projectID]) {
			return "project waiting session limit reached"
		}
	}
	return resourceBlock
}

func pendingNamedQueueSlots(cfg concurrencyConfig, usage concurrencyUsage, reserved map[string]int, queued []*session.Session, resourceBlock string) int {
	waiting := make(map[string]int, len(cfg.Queues))
	for _, sess := range queued {
		info := slotInfoForSession(sess)
		if info.child || reserved[sess.ID] != 0 || (resourceBlock != "" && !info.ignoreResourceLimits) {
			continue
		}
		waiting[info.queueName]++
	}
	slots := 0
	for _, queue := range cfg.Queues {
		free := concurrencyFreeSlots(queue.Limit, queue.WaitingLimit, usage.Queues[queue.Name], usage.WaitingQueues[queue.Name])
		slots += max(0, min(waiting[queue.Name], free))
	}
	return slots
}

func (s *Server) blockReasonLocked(st *concurrencyRuntime, sess *session.Session, info sessionSlotInfo, cfg concurrencyConfig, resourceBlock string, queued []*session.Session) string {
	usage := s.usageLocked(st, cfg, sess.ID)
	if !cfg.usesNamedQueue(info) {
		usage.Running += pendingNamedQueueSlots(cfg, usage, st.reserved, queued, resourceBlock)
	}
	return admissionBlockReason(info, cfg, usage, resourceBlock)
}

func (s *Server) queuedSessionBlockReason(sess *session.Session, queued []*session.Session) string {
	info := slotInfoForSession(sess)
	if info.child {
		return ""
	}
	cfg := s.loadConcurrencyConfig()
	resourceBlock := s.resourceBlockReason(cfg)
	st := s.concurrencyState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return s.blockReasonLocked(st, sess, info, cfg, resourceBlock, queued)
}

// reserveSessionSlot admits a session and holds its slot until releaseSessionSlot.
// Child sessions always pass: a parent waiting on its child must never deadlock.
func (s *Server) reserveSessionSlot(sess *session.Session) bool {
	return s.reserveQueuedSessionSlot(sess, nil)
}

func (s *Server) reserveQueuedSessionSlot(sess *session.Session, queued []*session.Session) bool {
	info := slotInfoForSession(sess)
	cfg := s.loadConcurrencyConfig()
	resourceBlock := ""
	if !info.child {
		resourceBlock = s.resourceBlockReason(cfg)
	}
	st := s.concurrencyState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if s.blockReasonLocked(st, sess, info, cfg, resourceBlock, queued) != "" {
		return false
	}
	st.reserved[sess.ID]++
	st.info[sess.ID] = info
	return true
}

func (s *Server) releaseSessionSlot(sessionID string) {
	st := s.concurrencyState()
	st.mu.Lock()
	if st.reserved[sessionID] <= 1 {
		delete(st.reserved, sessionID)
	} else {
		st.reserved[sessionID]--
	}
	st.mu.Unlock()
	s.notifySessionSlotFreed()
}

func (s *Server) notifySessionSlotFreed() {
	st := s.concurrencyState()
	st.mu.Lock()
	close(st.wake)
	st.wake = make(chan struct{})
	st.mu.Unlock()
	s.scheduleSessionQueueResume()
}

// scheduleSessionQueueResume coalesces bursts of run ends into one queue sweep.
func (s *Server) scheduleSessionQueueResume() {
	st := s.concurrencyState()
	if s.sessionManager == nil || !st.resumePending.CompareAndSwap(false, true) {
		return
	}
	go func() {
		time.Sleep(concurrencyResumeDebounce)
		st.resumePending.Store(false)
		s.resumeSerialSessionQueues()
	}()
}

// waitForSessionSlot blocks synchronous callers (Telegram, Slack) until the session is admitted.
// While waiting the session shows as queued and Stop cancels the wait without taking a slot.
func (s *Server) waitForSessionSlot(ctx context.Context, sess *session.Session) (func(), error) {
	release := func() { s.releaseSessionSlot(sess.ID) }
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.reserveSessionSlot(sess) {
		return release, nil
	}
	waitCtx, waiter := s.registerSlotWaiter(ctx, sess.ID)
	defer s.unregisterSlotWaiter(sess.ID, waiter)
	resumeStatus := sess.Status
	s.saveSlotWaitStatus(sess, session.StatusQueued)
	for {
		st := s.concurrencyState()
		st.mu.Lock()
		wake := st.wake
		st.mu.Unlock()
		queued, err := s.runnableQueuedSessions()
		if err != nil {
			logging.Warn("Failed to list queued sessions while %s waits for a slot: %v", sess.ID, err)
		}
		if waitCtx.Err() == nil && s.reserveQueuedSessionSlot(sess, queued) {
			if waitCtx.Err() == nil {
				s.saveSlotWaitStatus(sess, resumeStatus)
				return release, nil
			}
			s.releaseSessionSlot(sess.ID)
		}
		if err := waitCtx.Err(); err != nil {
			s.saveSlotWaitStatus(sess, session.StatusPaused)
			return nil, err
		}
		timer := time.NewTimer(concurrencyWaitPoll)
		select {
		case <-waitCtx.Done():
		case <-wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (s *Server) saveSlotWaitStatus(sess *session.Session, status session.Status) {
	sess.SetStatus(status)
	if err := s.sessionManager.Save(sess); err != nil {
		logging.Warn("Failed to save status %s of session %s waiting for a slot: %v", status, sess.ID, err)
	}
}

func (s *Server) registerSlotWaiter(ctx context.Context, sessionID string) (context.Context, *slotWaiter) {
	waitCtx, cancel := context.WithCancel(ctx)
	waiter := &slotWaiter{cancel: cancel, done: make(chan struct{})}
	st := s.concurrencyState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.waiters[sessionID] == nil {
		st.waiters[sessionID] = make(map[*slotWaiter]struct{})
	}
	st.waiters[sessionID][waiter] = struct{}{}
	return waitCtx, waiter
}

func (s *Server) unregisterSlotWaiter(sessionID string, waiter *slotWaiter) {
	st := s.concurrencyState()
	st.mu.Lock()
	delete(st.waiters[sessionID], waiter)
	if len(st.waiters[sessionID]) == 0 {
		delete(st.waiters, sessionID)
	}
	st.mu.Unlock()
	waiter.cancel()
	close(waiter.done)
}

// cancelSessionSlotWaiters stops waits for a slot and returns once each waiter saved its status.
func (s *Server) cancelSessionSlotWaiters(sessionID string) int {
	st := s.concurrencyState()
	st.mu.Lock()
	waiters := make([]*slotWaiter, 0, len(st.waiters[sessionID]))
	for waiter := range st.waiters[sessionID] {
		waiters = append(waiters, waiter)
	}
	st.mu.Unlock()
	for _, waiter := range waiters {
		waiter.cancel()
		<-waiter.done
	}
	return len(waiters)
}

func (s *Server) currentConcurrencyUsage() concurrencyUsage {
	cfg := s.loadConcurrencyConfig()
	st := s.concurrencyState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return s.usageLocked(st, cfg, "")
}
