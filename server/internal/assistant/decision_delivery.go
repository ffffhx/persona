package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// decisionDelivery describes the owner's question and delivery policy. Internal evidence and review
// notes may change without changing what the owner is asked to decide.
type decisionDelivery struct {
	Decision   reviewDecision
	Link       string
	Deadline   string
	Reversible bool
	CanWait    bool
}

func normalizedReviewDeadline(raw string, at time.Time) string {
	if at.IsZero() {
		return ""
	}
	if duration, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil {
		return duration.String() // a replay must not extend an existing relative deadline
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func (d decisionDelivery) key() string {
	data, _ := json.Marshal(d) // only strings, booleans and slices of those types
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (d decisionDelivery) matches(a acceptAsk, r TaskReview, key string) bool {
	if a.DecisionKey != "" {
		return a.DecisionKey == key
	}
	// Before the fingerprint existed, the review stored the resolved time but not the requested
	// duration. An explicit absolute time or the normal default can be proved from those records.
	deadline := ""
	if r.Deadline != nil {
		deadline = r.Deadline.UTC().Format(time.RFC3339Nano)
	}
	q := d.Decision
	return d.Deadline == deadline && d.Reversible == (r.Deadline != nil && r.Reversible != nil && *r.Reversible) &&
		(d.CanWait == a.ForBriefing || d.CanWait && !a.PushedAt.IsZero()) &&
		d.Link == a.Link && q.WhyOwner == r.WhyOwner && q.Reason == r.Reason && q.Recommend == r.Recommend &&
		q.CostOfWaiting == r.CostOfWaiting && slices.Equal(q.Options, r.Options)
}
