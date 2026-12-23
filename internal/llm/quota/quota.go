// Package quota detects provider usage-limit failures and remembers until when a
// provider has no quota left, so new work is not launched into an exhausted account.
package quota

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/config"
	"github.com/A2gent/brute/internal/llm/fallback"
)

// DefaultBlock is used when a quota failure does not say when the limit resets.
const DefaultBlock = time.Hour

// RateLimitBlock is used for short-lived limits without a reset hint.
// WHY: per-minute 429s clear quickly; blocking them for an hour would idle a provider.
const RateLimitBlock = time.Minute

var (
	codexResetsAtRe = regexp.MustCompile(`resets_at"?\s*[:=]\s*"?(\d{9,})`)
	codexResetsInRe = regexp.MustCompile(`resets_in_seconds"?\s*[:=]\s*"?(\d+)`)
	claudeEpochRe   = regexp.MustCompile(`(?i)limit reached\|(\d{9,})`)
	durationHintRe  = regexp.MustCompile(`(?i)(?:resets? in|reset after|retry in|retry after|retry-after:?|try again in|retrydelay"?\s*:\s*")\s*([0-9][0-9a-z .,]{0,60})`)
	durationPartRe  = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(days?|hours?|hrs?|minutes?|mins?|seconds?|secs?|ms|d|h|m|s)?`)
	clockResetRe    = regexp.MustCompile(`(?i)resets\s+(?:at\s+)?([^()\n]*?)\s*\(([A-Za-z_]+(?:/[A-Za-z0-9_+\-]+)*)\)`)
	resetDateRe     = regexp.MustCompile(`(?i)^([a-z]{3})[a-z]*\.?\s+(\d{1,2})(?:,|\s+at)?\s*`)
	resetClockRe    = regexp.MustCompile(`(?i)^(\d{1,2})(?::(\d{2}))?\s*(am|pm)?`)
)

// ParseLimit reports whether msg is a usage-limit failure and, when the message says
// so, when the limit resets. A zero time means the reset is unknown.
func ParseLimit(msg string, now time.Time) (time.Time, bool) {
	if !fallback.IsUsageLimitError(msg) {
		return time.Time{}, false
	}
	for _, parse := range []func(string, time.Time) time.Time{codexReset, claudeEpochReset, durationReset, clockReset} {
		if until := parse(msg, now); until.After(now) {
			return until, true
		}
	}
	if !fallback.IsSpentPlanError(msg) {
		return now.Add(RateLimitBlock), true
	}
	return time.Time{}, true
}

func codexReset(msg string, now time.Time) time.Time {
	if m := codexResetsAtRe.FindStringSubmatch(msg); m != nil {
		if sec, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return time.Unix(sec, 0)
		}
	}
	if m := codexResetsInRe.FindStringSubmatch(msg); m != nil {
		if sec, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return now.Add(time.Duration(sec) * time.Second)
		}
	}
	return time.Time{}
}

func claudeEpochReset(msg string, _ time.Time) time.Time {
	if m := claudeEpochRe.FindStringSubmatch(msg); m != nil {
		if sec, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return time.Unix(sec, 0)
		}
	}
	return time.Time{}
}

func durationReset(msg string, now time.Time) time.Time {
	m := durationHintRe.FindStringSubmatch(msg)
	if m == nil {
		return time.Time{}
	}
	var total time.Duration
	for _, part := range durationPartRe.FindAllStringSubmatch(m[1], -1) {
		value, err := strconv.ParseFloat(part[1], 64)
		if err != nil {
			continue
		}
		total += time.Duration(value * float64(durationUnit(part[2])))
	}
	if total <= 0 {
		return time.Time{}
	}
	return now.Add(total)
}

func durationUnit(unit string) time.Duration {
	unit = strings.ToLower(unit)
	switch {
	case unit == "ms":
		return time.Millisecond
	case strings.HasPrefix(unit, "d"):
		return 24 * time.Hour
	case strings.HasPrefix(unit, "h"):
		return time.Hour
	case strings.HasPrefix(unit, "m"):
		return time.Minute
	default:
		return time.Second
	}
}

// clockReset reads Claude's "resets Dec 11 at 5am (Europe/Tallinn)" and "resets 5am (UTC)".
func clockReset(msg string, now time.Time) time.Time {
	m := clockResetRe.FindStringSubmatch(msg)
	if m == nil {
		return time.Time{}
	}
	loc, err := time.LoadLocation(m[2])
	if err != nil {
		loc = now.Location()
	}
	local := now.In(loc)
	text := strings.TrimSpace(m[1])
	year, month, day := local.Date()
	dated := false
	if d := resetDateRe.FindStringSubmatch(text); d != nil {
		parsed, err := time.Parse("Jan", strings.ToUpper(d[1][:1])+strings.ToLower(d[1][1:3]))
		dayNum, dayErr := strconv.Atoi(d[2])
		if err == nil && dayErr == nil {
			month, day, dated = parsed.Month(), dayNum, true
			text = text[len(d[0]):]
		}
	}
	hour, minute := 0, 0
	if c := resetClockRe.FindStringSubmatch(strings.TrimSpace(text)); c != nil {
		hour, _ = strconv.Atoi(c[1])
		minute, _ = strconv.Atoi(c[2])
		switch strings.ToLower(c[3]) {
		case "pm":
			if hour < 12 {
				hour += 12
			}
		case "am":
			if hour == 12 {
				hour = 0
			}
		}
	} else if !dated {
		return time.Time{}
	}
	until := time.Date(year, month, day, hour, minute, 0, 0, loc)
	switch {
	case !dated && !until.After(now):
		until = until.AddDate(0, 0, 1)
	case dated && until.Before(now.Add(-24*time.Hour)):
		until = until.AddDate(1, 0, 0)
	}
	return until
}

// Registry remembers, per provider, until when it has no quota left.
type Registry struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func NewRegistry() *Registry {
	return &Registry{until: map[string]time.Time{}}
}

// Default is the process-wide registry for callers without their own.
var Default = NewRegistry()

// Record blocks provider until the given reset (DefaultBlock from now when unknown)
// and returns the effective reset. A later reset already on record wins.
func (r *Registry) Record(provider string, until time.Time, now time.Time) time.Time {
	key := config.NormalizeProviderRef(provider)
	if key == "" {
		return time.Time{}
	}
	if !until.After(now) {
		until = now.Add(DefaultBlock)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing := r.until[key]; existing.After(until) {
		return existing
	}
	r.until[key] = until
	return until
}

// BlockedUntil reports whether provider is still waiting for quota at now.
func (r *Registry) BlockedUntil(provider string, now time.Time) (time.Time, bool) {
	key := config.NormalizeProviderRef(provider)
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.until[key]
	if !ok {
		return time.Time{}, false
	}
	if !until.After(now) {
		delete(r.until, key)
		return time.Time{}, false
	}
	return until, true
}

func (r *Registry) ClearShort(provider string, now time.Time) {
	key := config.NormalizeProviderRef(provider)
	r.mu.Lock()
	defer r.mu.Unlock()
	if until, ok := r.until[key]; ok && until.Sub(now) <= RateLimitBlock {
		delete(r.until, key)
	}
}
