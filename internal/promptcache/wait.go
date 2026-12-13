package promptcache

import (
	"context"
	"sync"
	"time"
)

// WHY: no Brute tool blocks longer than 30 minutes, so an entry untouched for
// an hour belongs to a wait that ended without anyone resetting it.
const trackerIdleReset = time.Hour

type waitState struct {
	clamps   int
	lastCall time.Time
}

// Tracker counts the clamps granted to each session's current continuous wait,
// so the keepalive budget spans repeated calls of a blocking tool.
type Tracker struct {
	mu    sync.Mutex
	waits map[string]waitState
}

func NewTracker() *Tracker {
	return &Tracker{waits: make(map[string]waitState)}
}

var defaultTracker = NewTracker()

// Clamp returns how long a blocking call may wait. Until MaxRefreshes clamps
// were granted a longer request is cut to one slice, so the model's re-poll
// reaches the provider before the cache expires. clamped is false when the
// full requested duration is granted.
func (t *Tracker) Clamp(sessionID string, policy Policy, requested time.Duration, now time.Time) (allowed time.Duration, clamped bool) {
	slice := policy.Slice()
	if t == nil || sessionID == "" || !policy.KeepWarm() {
		return requested, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, state := range t.waits {
		if now.Sub(state.lastCall) > trackerIdleReset {
			delete(t.waits, id)
		}
	}
	state := t.waits[sessionID]
	if now.Sub(state.lastCall) > slice+policy.TTL {
		// The cache lapsed since the previous call, so its budget is moot.
		state.clamps = 0
	}
	state.lastCall = now
	clamp := requested > slice && state.clamps < MaxRefreshes
	if clamp {
		state.clamps++
	}
	t.waits[sessionID] = state
	if !clamp {
		return requested, false
	}
	return slice, true
}

func (t *Tracker) Reset(sessionID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.waits, sessionID)
	t.mu.Unlock()
}

// Wait is attached to the context of tool calls of a session whose provider
// cache is worth keeping warm.
type Wait struct {
	SessionID string
	Policy    Policy
	// Tracker defaults to the process-wide tracker.
	Tracker *Tracker
}

func (w Wait) tracker() *Tracker {
	if w.Tracker != nil {
		return w.Tracker
	}
	return defaultTracker
}

type waitKey struct{}

func WithWait(ctx context.Context, wait Wait) context.Context {
	return context.WithValue(ctx, waitKey{}, wait)
}

// ClampWait is Tracker.Clamp for the session attached to ctx; without one the
// requested duration is returned unchanged.
func ClampWait(ctx context.Context, requested time.Duration) (time.Duration, bool) {
	wait, ok := ctx.Value(waitKey{}).(Wait)
	if !ok {
		return requested, false
	}
	return wait.tracker().Clamp(wait.SessionID, wait.Policy, requested, time.Now())
}

// WaitDone ends the continuous wait of the session attached to ctx: the awaited
// thing happened, so the next wait starts with a fresh budget.
func WaitDone(ctx context.Context) {
	if wait, ok := ctx.Value(waitKey{}).(Wait); ok {
		wait.tracker().Reset(wait.SessionID)
	}
}

// ResetSession starts a fresh budget in the process-wide tracker, e.g. on a new turn.
func ResetSession(sessionID string) {
	defaultTracker.Reset(sessionID)
}
