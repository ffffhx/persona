package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/lazyre"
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
	agyUsageBackoffMax    = 30 * time.Minute
	agyUsageLongCooldown  = 30 * time.Minute
	agyUsageRetryAfterMax = 6 * time.Hour
)

type agyUsageFailureKind int

const (
	agyUsageTransient   agyUsageFailureKind = iota // timeout, network, 5xx, empty answer
	agyUsageRateLimited                            // 429 / RESOURCE_EXHAUSTED / rate limit
	agyUsageRefused                                // signed out, 401/403, region or account eligibility
)

var (
	// agyUsageSleep waits d unless ctx ends first; tests replace it so the quick retry does not take real seconds.
	agyUsageSleep = func(ctx context.Context, d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	agyRateLimitedText = lazyre.New(`(?i)\b429\b|too many requests|resource[_ ]?exhausted|rate[ _-]?limit(?:ed|[ _-]exceeded)?\b`)
	agyRefusedText     = lazyre.New(`(?i)\b40[13]\b|unauthenticated|unauthori[sz]ed|permission[_ ]denied|forbidden|` +
		`not (?:signed|logged) in|(?:sign|log)[- ]?in required|not eligible|invalid_grant|invalid (?:credentials|token)|auth(?:entication)? required|unsupported (?:country|region)|` +
		`not (?:currently )?available in (?:your|this) (?:location|country|region)|user location is not supported|region[_ ]unsupported`)
)

// The CLI and ACP paths share a single synchronous probe. Stop switching paths as
// soon as either one reports a refusal, so a fallback cannot bypass the cooldown.
type agyUsageFailure struct {
	kind       agyUsageFailureKind
	retryAfter time.Duration
}

func (l agyUsageLauncher) coolingDown() bool {
	return l.failure != nil && l.failure.kind != agyUsageTransient
}

func (l agyUsageLauncher) noteFailure(kind agyUsageFailureKind, after time.Duration) {
	if l.failure != nil && kind != agyUsageTransient {
		*l.failure = agyUsageFailure{kind: kind, retryAfter: after}
	}
}

// classifyAgyUsageText reads a failed `agy usage --json` (or ACP) answer's text.
func classifyAgyUsageText(text []byte) agyUsageFailureKind {
	switch {
	case len(text) == 0:
		return agyUsageTransient
	case agyRefusedText.Match(text):
		return agyUsageRefused
	case agyRateLimitedText.Match(text):
		return agyUsageRateLimited
	default:
		return agyUsageTransient
	}
}

// classifyAgyUsageErr maps a native language-server error onto a failure kind and its Retry-After.
func classifyAgyUsageErr(err error) (agyUsageFailureKind, time.Duration) {
	var status *quota.NativeStatusError
	if !errors.As(err, &status) {
		return agyUsageTransient, 0
	}
	switch {
	case status.StatusCode == 429:
		return agyUsageRateLimited, status.RetryAfter
	case status.StatusCode == 401 || status.StatusCode == 403:
		return agyUsageRefused, 0
	default:
		return agyUsageTransient, 0
	}
}

// agyUsageFailureDelay is how long a source waits after a failed read. fails counts the consecutive transient failures
// including this one (1 for the first); it is ignored for rate limiting and refusals.
func agyUsageFailureDelay(kind agyUsageFailureKind, retryAfter time.Duration, fails int) time.Duration {
	switch kind {
	case agyUsageRateLimited:
		if retryAfter > 0 {
			return min(retryAfter, agyUsageRetryAfterMax)
		}
		return agyUsageLongCooldown
	case agyUsageRefused:
		return agyUsageLongCooldown
	}
	delay := agyUsageBackoffBase
	for i := 1; i < fails && delay < agyUsageBackoffMax; i++ {
		delay *= 2
	}
	return min(delay, agyUsageBackoffMax)
}
