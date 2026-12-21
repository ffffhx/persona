package quota

import "github.com/nwverse/persona/server/internal/lazyre"

// FailureKind distinguishes retryable errors from explicit provider refusals.
type FailureKind int

const (
	Transient   FailureKind = iota // timeout, network, 5xx, empty answer
	RateLimited                    // 429 / RESOURCE_EXHAUSTED / rate limit
	Refused                        // signed out, 401/403, region or account eligibility
)

var (
	rateLimitedText = lazyre.New(`(?i)\b429\b|too many requests|resource[_ ]?exhausted|rate[ _-]?limit(?:ed|[ _-]exceeded)?\b`)
	refusedText     = lazyre.New(`(?i)\b40[13]\b|unauthenticated|unauthori[sz]ed|permission[_ ]denied|forbidden|` +
		`not (?:signed|logged) in|(?:sign|log)[- ]?in required|not eligible|invalid_grant|invalid (?:credentials|token)|auth(?:entication)? required|unsupported (?:country|region)|` +
		`not (?:currently )?available in (?:your|this) (?:location|country|region)|user location is not supported|region[_ ]unsupported`)
)

// ClassifyFailureText reads a failed quota command or RPC reply without retaining its contents.
func ClassifyFailureText(text []byte) FailureKind {
	switch {
	case len(text) == 0:
		return Transient
	case refusedText.Match(text):
		return Refused
	case rateLimitedText.Match(text):
		return RateLimited
	default:
		return Transient
	}
}
