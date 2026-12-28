package parkwatch

import (
	"context"
	"strings"
	"time"
)

// ReplacedWait reports whether the outside wait still on a to-do is one a later review replaced. The ledger's latest
// automatic park (todo_wait) parked the to-do on these same words (parkReason is waitingOn), a later review followed
// it (followed: its supervisor asked the owner, parked it on something else or sent it back), and that replaced park
// was not dealt with yet (dealtAt is zero). Such a wait is not one to park on again once the later review's own wait
// ends, for example when the owner answered the card. A replaced park that was dealt with no longer counts, so the
// same words saved afterwards are a new wait.
func ReplacedWait(waitingOn, parkReason string, followed bool, dealtAt time.Time) bool {
	return waitingOn != "" && followed && parkReason == waitingOn && dealtAt.IsZero()
}

// MarkWaitReplaced records on the automatic park of at that its replaced wait was dealt with. It reports false when
// the park is gone or was marked already.
type MarkWaitReplaced func(ctx context.Context, id string, at, now time.Time) (bool, error)

// ClearReplacedWait takes the wait a later review replaced (ReplacedWait) off to-do id instead of parking the to-do
// on it again, and reports whether it came off. The ledger is marked first: when taking the wait off then fails, the
// wait is parked once more as it was before, rather than a wait saved later being taken for the replaced one.
func ClearReplacedWait(ctx context.Context, mark MarkWaitReplaced, clearWait func(ctx context.Context, id string) error,
	logf func(format string, args ...any), id, waitingOn string, at, now time.Time) bool {
	marked, err := mark(ctx, id, at, now)
	if err != nil {
		logf("task %s: mark the replaced external wait: %v", id, err)
	}
	if err != nil || !marked {
		return false
	}
	if err := clearWait(ctx, id); err != nil {
		logf("task %s: clear the replaced external wait: %v", id, err)
		return false
	}
	logf("task %s: its external wait %q was replaced by a later review: cleared, not parked again", id,
		clip(strings.Join(strings.Fields(waitingOn), " "), 80))
	return true
}

// KeepReplacedWait is for a caller that just saved the to-do's outside wait on purpose (todo_update, task_update with
// a wait): the wait is the one meant now, the same words as a replaced one included. It marks the replaced park as
// dealt with, so the wait is parked as a new one, and reports whether the ledger changed.
func KeepReplacedWait(ctx context.Context, mark MarkWaitReplaced, logf func(format string, args ...any), id string,
	at, now time.Time) bool {
	marked, err := mark(ctx, id, at, now)
	if err != nil {
		logf("task %s: keep the external wait saved again: %v", id, err)
	}
	return err == nil && marked
}
