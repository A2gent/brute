package fallback

import "strings"

// IsUsageLimitError reports a failure caused by the account running out of quota,
// credits or rate limit, as opposed to a problem with the request itself.
// Callers use it to drop cached usage snapshots that still say the provider is fine.
func IsUsageLimitError(reason string) bool {
	msg := strings.ToLower(reason)
	return isRateLimitMessage(msg) || isQuotaMessage(msg)
}

// IsQuotaError reports an exhausted plan or balance, not a short-lived rate limit.
func IsQuotaError(reason string) bool {
	return isQuotaMessage(strings.ToLower(reason))
}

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
