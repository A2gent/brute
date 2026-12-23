package fallback

import (
	"regexp"
	"strings"
)

// IsUsageLimitError reports a failure caused by the account running out of quota,
// credits or rate limit, as opposed to a problem with the request itself.
// Callers use it to drop cached usage snapshots that still say the provider is fine.
func IsUsageLimitError(reason string) bool {
	msg := strings.ToLower(reason)
	return isRateLimitMessage(msg) || isQuotaMessage(msg)
}

// IsSpentPlanError reports a quota failure that a retry backoff cannot outlast.
// WHY: per-minute quotas and overloaded servers recover within seconds and use the
// same words, so they keep their retries on the same provider.
func IsSpentPlanError(reason string) bool {
	msg := strings.ToLower(reason)
	if !isQuotaMessage(msg) || hasStatusCodeInRange(msg, 500, 599) {
		return false
	}
	return longLimitResetRe.MatchString(msg) || !shortLivedLimitRe.MatchString(msg)
}

const limitResetPrefix = `(?:resets? (?:after|in)|retry (?:after|in)|try again in|retrydelay"?\s*[:=]\s*")\s*`

var (
	longLimitResetRe  = regexp.MustCompile(limitResetPrefix + `(?:\d+(?:\.\d+)?\s*[dh]|\d{3,}(?:\.\d+)?\s*s)`)
	shortLivedLimitRe = regexp.MustCompile(`per[ _-]?min|overloaded|resource has been exhausted|` + limitResetPrefix + `(?:\d{1,2}(?:\.\d+)?\s*(?:s|secs?|seconds?)|\d+(?:\.\d+)?\s*ms)\b`)
)

func isRateLimitMessage(msg string) bool {
	return strings.Contains(msg, "rate limit") || strings.Contains(msg, "ratelimit") || strings.Contains(msg, "429")
}

// Exhausted subscription plans are reported in plain words ("You've hit your
// session limit", "usage limit reached", "5-hour limit reached · resets 3pm") without
// any quota or billing keyword.
func isQuotaMessage(msg string) bool {
	return strings.Contains(msg, "billing") || strings.Contains(msg, "insufficient") || strings.Contains(msg, "quota") ||
		strings.Contains(msg, "usage limit") || strings.Contains(msg, "usage_limit") || (strings.Contains(msg, "limit") && (strings.Contains(msg, "hit your") || strings.Contains(msg, "resets")))
}
