package inboxcontext

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A needs-you alert whose push was kept for later is written down as queued, and that entry stays as it is. When the
// kept request is sent again and the hub gives a final answer, the notifications log settles its record and hands
// the answer over (Replays), and a pass writes one more entry after the queued one: what the hub answered, under the
// same notification id, at the time the answer was learned. That time is when the result was confirmed. It is not
// when a device got anything: the hub's answer counts the device routes it handed the push to and is no receipt.
//
// The entry is all that changes. The decision, the time the item last alerted the owner, what keeps the next message
// quiet, the verdicts of mentions decided message by message and every switch stay as the first answer left them.
// Nothing is asked of the hub here, so an entry that could not be written or saved asks for no second push.
//
// The answers wait in the notifications log's memory, at most 64 of them and each for 10 minutes
// (notifylog/inbox_replays.go), and what a pass knows of an entry's save is in memory too. So an answer that was not
// written before the assistant restarted, or within that time, is lost: the item's entries end at queued, which is
// still true of the push as it was asked for. An answer the outbox brings again after a restart is written then, and
// one whose entry the item already keeps is not written twice.

// What became of a push that was kept for later, once the hub answered the request that was sent again. They are
// outcomes of entries only: a marker's own outcome is never one of them.
const (
	NeedsYouAlertLaterSent    = "later_sent"     // the hub handed it to at least one device route
	NeedsYouAlertLaterKept    = "later_kept"     // no device is connected: the hub keeps it for an offline one
	NeedsYouAlertLaterHeld    = "later_held"     // push grading, an attention mode or the decision gate kept it back
	NeedsYouAlertLaterNotSent = "later_not_sent" // no device takes it, or the hub dropped it
	NeedsYouAlertLaterUnknown = "later_unknown"  // the hub took it and did not say where it went
)

// NeedsYouAlertModeAnswers is the mode of a pass that decides nothing and asks for no push: it only writes down the
// later answers to pushes that were kept for later. No environment names it (ParseNeedsYouAlertMode never returns
// it). The inbox starts such a pass when its outbox settled a batch: a batch says nothing about the inbox's items,
// so it is no occasion to decide them, and one that settled no alert finds no answer and reads no item.
const NeedsYouAlertModeAnswers = "answers"

// NeedsYouAlertPassMode is the mode of a pass the inbox starts: the configured one (ParseNeedsYouAlertMode), or, for
// a pass that is only to write down later answers, NeedsYouAlertModeAnswers. An alert that is off stays off.
func NeedsYouAlertPassMode(raw string, answersOnly bool) string {
	mode := ParseNeedsYouAlertMode(raw)
	if answersOnly && mode != NeedsYouAlertModeOff {
		return NeedsYouAlertModeAnswers
	}
	return mode
}

// needsYouAlertLaterRetry is how long an entry that is not known to be stored waits before a pass saves its item
// again. A save tells the inbox that it changed, which starts a pass: without the wait a store that is down would
// have each failed save start the next one. With it a failed save is tried again by a pass that something else
// started, at most once in this time.
const needsYouAlertLaterRetry = time.Minute

// needsYouAlertIsLater says whether outcome is one of the later answers.
func needsYouAlertIsLater(outcome string) bool {
	switch outcome {
	case NeedsYouAlertLaterSent, NeedsYouAlertLaterKept, NeedsYouAlertLaterHeld, NeedsYouAlertLaterNotSent, NeedsYouAlertLaterUnknown:
		return true
	}
	return false
}

// Replays adds the later answers to pushes that were kept for later. take is the notifications log's: it drops the
// answers named in written, then calls each once per answer it can vouch for, with the notification's id, the inbox
// item its saved record names, the hub's answer and when the log learned it. missed reads an answer as the push's own
// entry does: why no device took the push, "" when one did or the hub did not say. save is the inbox's save of the
// items an entry was written into, and ctx the context it is called with, marked as such a save's
// (NeedsYouAnswersOnly): what the save wrote is what the inbox reports from inside it (NeedsYouAnswersWrote), not
// what save returns. All three are called without the lock.
func (h NeedsYouAlertHost[T]) Replays(ctx context.Context, take func(written []string, each func(id, itemID string, res assistantwire.NotifyResult, at time.Time)), missed func(assistantwire.NotifyResult) string, save func(ctx context.Context, items []T) map[string]bool) NeedsYouAlertHost[T] {
	h.ctx, h.replays, h.missed, h.store = ctx, take, missed, save
	return h
}

// needsYouAnswersSave is what one save of entries left by later answers is known to have written: the ids of the
// rows a store took. It travels in the save's context. over ends it: what is saved with that context afterwards is
// no longer this save.
type needsYouAnswersSave struct {
	mu    sync.Mutex
	wrote map[string]bool
	over  bool
}

type needsYouAnswersKey struct{}

// needsYouAnswersOf is the save ctx belongs to while it runs, nil for any other context.
func needsYouAnswersOf(ctx context.Context) *needsYouAnswersSave {
	save, _ := ctx.Value(needsYouAnswersKey{}).(*needsYouAnswersSave)
	if save == nil {
		return nil
	}
	save.mu.Lock()
	defer save.mu.Unlock()
	if save.over {
		return nil
	}
	return save
}

// NeedsYouAnswersOnly says whether ctx is that of a save made only to keep the entries later answers left, while
// that save runs. Such a save changes no message of any item, so the inbox change it announces is no occasion to
// decide the inbox again: the pass the inbox starts for it is one in NeedsYouAlertModeAnswers. The items it saved
// are announced as changed like any other's.
func NeedsYouAnswersOnly(ctx context.Context) bool { return needsYouAnswersOf(ctx) != nil }

// NeedsYouAnswersWrote is the inbox's report from inside a save, once a store answered for the n rows it was given:
// id names row i and failed the rows that could not be written. It is kept for a save of later answers' entries and
// does nothing in any other. A save that had no store, or that skipped an item, reports nothing for it: only a row a
// store took counts as written.
func NeedsYouAnswersWrote(ctx context.Context, failed map[string]bool, n int, id func(i int) string) {
	save := needsYouAnswersOf(ctx)
	if save == nil {
		return
	}
	save.mu.Lock()
	defer save.mu.Unlock()
	for i := range n {
		if row := id(i); !failed[row] {
			save.wrote[row] = true
		}
	}
}

// needsYouAlertLater reads the hub's answer to a push that was sent again, as the first answer to a push is read
// (NeedsYouAlertPushOutcome, NeedsYouAlertPushDelivery, needsYouAlertPushShown), so the two entries of one alert
// never use two readings. final is false for an answer that settles nothing: not acknowledged, kept for later once
// more, or a push the hub no longer knows the fate of. That the hub acknowledged the push and held nothing back does
// not make it one a device route took: only a device count above zero does. No count at all is written down as not
// reported, a count of zero as kept for an offline device or as not sent, and a hold or a drop with the hub's reason.
func needsYouAlertLater(res assistantwire.NotifyResult, missed string) (outcome, hubSaid string, final bool) {
	if !res.OK || res.Queued || res.Unknown {
		return "", "", false
	}
	first, hubSaid := NeedsYouAlertPushOutcome(nil, missed, res.Reason)
	if first == NeedsYouAlertSent && res.Devices == nil {
		hubSaid = NeedsYouSaidDevicesUnreported
	}
	switch needsYouAlertPushShown(first, hubSaid, NeedsYouAlertPushDelivery(nil, false, res, first)) {
	case NeedsYouAlertSent:
		if res.Devices == nil || *res.Devices <= 0 { // whatever missed said: no count above zero, no device route named
			return NeedsYouAlertLaterUnknown, NeedsYouSaidDevicesUnreported, true
		}
		return NeedsYouAlertLaterSent, hubSaid, true
	case NeedsYouAlertQueued:
		return NeedsYouAlertLaterKept, hubSaid, true
	case NeedsYouAlertHeld:
		return NeedsYouAlertLaterHeld, hubSaid, true
	case NeedsYouAlertUnknown:
		return NeedsYouAlertLaterUnknown, hubSaid, true
	}
	return NeedsYouAlertLaterNotSent, hubSaid, true
}

// needsYouAlertIDOf says whether id is a needs-you alert's notification id for the item (NeedsYouAlertID).
func needsYouAlertIDOf(id, itemID string) bool {
	sum, ok := strings.CutPrefix(id, "inbox-needs-you-"+itemID+"-")
	return ok && itemID != "" && len(sum) == 12 && !strings.Contains(sum, "-")
}

// laterEntry finds, among the decisions the marker keeps, the entries of the push asked for under id: queued is the
// queued one's place and later the place of the entry a later answer left, -1 without one.
func (m *NeedsYouAlertMark) laterEntry(id string) (queued, later int) {
	queued, later = -1, -1
	for i, d := range m.state.Log {
		switch {
		case cmp.Or(d.PushID, d.NotificationID) != id:
		case needsYouAlertIsLater(d.Outcome):
			later = i
		case d.Outcome == NeedsYouAlertQueued:
			queued = i
		}
	}
	return queued, later
}

// needsYouAlertReplay is one answer the notifications log handed over, and the item a pass saves for it.
type needsYouAlertReplay[T comparable] struct {
	id, itemID string
	res        assistantwire.NotifyResult
	at         time.Time
	item       T
}

// settleNeedsYouAlertReplays writes down the later answers the notifications log holds for the inbox: for each, one
// entry after the queued one it answers, in the item's marker. The answers are read without the lock, the entries
// written with it held, the items saved without it, and the answers named to the log as written last, so the log's
// lock and the inbox's are never held together.
//
// An answer is named as written, and so dropped by the log, only once its entry is known to be stored: the inbox
// reported, from inside this save, that a store took the item's row (NeedsYouAnswersWrote). A save without a store,
// one that failed for the item or one that skipped it reports nothing, and the answer stays with the log for the
// next pass. The entry itself is written once: it is found in the item the answer's record
// names, by the id its push was asked for under, and a pass that finds it there writes no second one. What it does
// with it depends on what the entry says of its save (needsYouAlertDecision.stored, tried):
//   - stored: the answer is a repeat of one already settled, and is named as written.
//   - tried a moment ago: another pass is saving the item, or a save just failed. The answer is left with the log
//     and the item is not saved, so two passes never confirm one save early, and a failed save does not start the
//     next one (needsYouAlertLaterRetry).
//   - neither: the item is saved again, and the answer named as written when that save is known to be stored.
//
// Each answer keeps its own entry and its own confirmation, by notification id. The save is by item: an item that
// got several answers in one pass is saved, and announced as changed, once. A row a store took holds every entry
// the item kept when it was written, so it confirms all of that item's answers of this pass, also one that was left
// alone because its own save was tried a moment ago.
//
// An answer whose item is not in the inbox, or whose queued entry is not written yet (the answer can be learned
// before the pass that asked for the push writes it down), is left with the log until the log drops it as too old.
// An answer that is not a needs-you alert's for its item, or that settles nothing, is named as written and left
// alone: it would never find an entry.
//
// The entry takes the queued one's messages and reason, and the time the answer was learned, or the queued entry's
// when the answer was learned first, so the queued entry always reads first. Entries keep the order they were
// written in where they fall in one place, so an entry written late can follow a newer message's.
func settleNeedsYouAlertReplays[T comparable](h NeedsYouAlertHost[T]) {
	if h.ctx == nil || h.replays == nil || h.missed == nil || h.store == nil {
		return
	}
	var answers []needsYouAlertReplay[T]
	h.replays(nil, func(id, itemID string, res assistantwire.NotifyResult, at time.Time) {
		answers = append(answers, needsYouAlertReplay[T]{id: id, itemID: itemID, res: res, at: at})
	})
	if len(answers) == 0 {
		return
	}
	var written []string
	var saving, waiting []needsYouAlertReplay[T]
	var changed []T
	now := h.now().UTC()
	h.lock.Lock()
	items := h.items()
	for _, a := range answers {
		outcome, hubSaid, final := needsYouAlertLater(a.res, h.missed(a.res))
		if !final || !needsYouAlertIDOf(a.id, a.itemID) {
			written = append(written, a.id)
			continue
		}
		it, ok := items[a.itemID]
		if !ok {
			continue
		}
		mark := *h.view(it).mark
		if mark == nil {
			continue
		}
		queued, later := mark.laterEntry(a.id)
		a.item = it
		switch {
		case later >= 0 && mark.state.Log[later].stored:
			written = append(written, a.id)
			continue
		case later >= 0 && now.Sub(mark.state.Log[later].tried) < needsYouAlertLaterRetry:
			waiting = append(waiting, a) // not saved for this answer; confirmed if another answer saves the item now
			continue
		case later >= 0:
		case queued >= 0:
			first := mark.state.Log[queued]
			at := a.at.UTC()
			if at.Before(first.At) {
				at = first.At
			}
			noteNeedsYouAlert(h, it, mark, first.Of, at, outcome, first.Reason, hubSaid, a.id, needsYouRecordSaved)
			later = len(mark.state.Log) - 1
		default:
			continue
		}
		mark.state.Log[later].tried = now
		saving = append(saving, a)
		if !slices.Contains(changed, it) { // one row and one announcement for an item, however many answers it got
			changed = append(changed, it)
		}
	}
	h.lock.Unlock()
	if len(changed) > 0 {
		save := &needsYouAnswersSave{wrote: map[string]bool{}}
		h.store(context.WithValue(h.ctx, needsYouAnswersKey{}, save), changed)
		save.mu.Lock()
		save.over = true
		wrote := save.wrote
		save.mu.Unlock()
		h.lock.Lock()
		for _, a := range append(saving, waiting...) {
			if !wrote[a.itemID] {
				continue // not known to be stored: the answer stays with the log, and the entry is not written again
			}
			written = append(written, a.id)
			if mark := *h.view(a.item).mark; mark != nil {
				if _, later := mark.laterEntry(a.id); later >= 0 {
					mark.state.Log[later].stored = true
				}
			}
		}
		h.lock.Unlock()
	}
	if len(written) > 0 {
		h.replays(written, nil)
	}
}
