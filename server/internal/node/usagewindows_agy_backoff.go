package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
)

// How a failed Antigravity quota read is retried (docs/server/usage-windows.md). A single blip used to leave an account
// unread for half an hour; now:
//
//   - a transient failure (timeout, network, 5xx, an empty answer) is read again once after agyUsageQuickRetry on the
//     first scheduled failure; if that fails too, the source waits 5, 10, 20, then at most 30 minutes for each further
//     consecutive failure, and any success clears the count;
//   - rate limiting (429, RESOURCE_EXHAUSTED) waits the server's Retry-After, or agyUsageLongCooldown without one;
//   - a refusal that retrying cannot fix (not signed in, 401/403, an account not eligible in this region) waits
//     agyUsageLongCooldown without the quick retry.
//
// Every read stays a quota read (RetrieveUserQuotaSummary / `agy usage --json`): none of this runs a model request.
const (
	agyUsageQuickRetry    = 15 * time.Second
	agyUsageBackoffBase   = 5 * time.Minute
	agyUsageErrorBackoff  = agyUsageBackoffBase
	agyUsageBackoffMax    = 30 * time.Minute
	agyUsageLongCooldown  = 30 * time.Minute
	agyUsageRetryAfterMax = 6 * time.Hour
)

// agyUsageSleep waits d unless ctx ends first; tests replace it so the quick retry does not take real seconds.
var agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// The CLI and ACP paths share a single synchronous probe. Stop switching paths as
// soon as either one reports a refusal, so a fallback cannot bypass the cooldown.
type agyUsageFailure struct {
	kind       quota.FailureKind
	retryAfter time.Duration
}

func (l agyUsageLauncher) coolingDown() bool {
	return l.failure != nil && l.failure.kind != quota.Transient
}

func (l agyUsageLauncher) rateLimited() bool {
	return l.failure != nil && l.failure.kind == quota.RateLimited
}

func (l agyUsageLauncher) clearFailure() {
	if l.failure != nil {
		*l.failure = agyUsageFailure{}
	}
}

func (l agyUsageLauncher) noteFailure(kind quota.FailureKind, after time.Duration) {
	if l.failure != nil && kind != quota.Transient {
		*l.failure = agyUsageFailure{kind: kind, retryAfter: after}
	}
}

// classifyAgyUsageErr maps a native language-server error onto a failure kind and its Retry-After.
func classifyAgyUsageErr(err error) (quota.FailureKind, time.Duration) {
	var status *quota.NativeStatusError
	if !errors.As(err, &status) {
		return quota.Transient, 0
	}
	switch {
	case status.StatusCode == 429:
		return quota.RateLimited, status.RetryAfter
	case status.StatusCode == 401 || status.StatusCode == 403:
		return quota.Refused, 0
	default:
		return status.DetailKind, status.RetryAfter
	}
}

// agyUsageFailureDelay is how long a source waits after a failed read. fails counts the consecutive transient failures
// including this one (1 for the first); it is ignored for rate limiting and refusals.
func agyUsageFailureDelay(kind quota.FailureKind, retryAfter time.Duration, fails int) time.Duration {
	switch kind {
	case quota.RateLimited:
		if retryAfter > 0 {
			return min(retryAfter, agyUsageRetryAfterMax)
		}
		return agyUsageLongCooldown
	case quota.Refused:
		return agyUsageLongCooldown
	}
	delay := agyUsageBackoffBase
	for i := 1; i < fails && delay < agyUsageBackoffMax; i++ {
		delay *= 2
	}
	return min(delay, agyUsageBackoffMax)
}
