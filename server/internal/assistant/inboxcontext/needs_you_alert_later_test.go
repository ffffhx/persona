package inboxcontext

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// These tests are about the entry a queued alert gets once the hub answered the request that was sent again
// (needs_you_alert_later.go). The notifications log and the inbox's save are fakes, and every id, chat and answer is
// made up: no connector, hub or store is asked.

// laterAnswer is one answer the fake notifications log holds for the inbox.
type laterAnswer struct {
	id, itemID string
	res        assistantwire.NotifyResult
	at         time.Time
}

// alertLater is what a pass is handed for the later answers, beside the fake inbox b: a notifications log that hands
// out the answers it holds until they are named as written, and a save that reports what its store took.
type alertLater struct {
	b        *alertBook
	answers  []laterAnswer
	dropped  []string        // the ids the pass named as written, in order
	failRows map[string]bool // rows the store cannot write
	skipRows map[string]bool // rows the save leaves out: the item is no longer the inbox's
	noStore  bool            // the save has no store to write to
	saves    [][]string      // the items each save was asked for
	only     []bool          // whether each save's context was marked as a save of later answers
	during   func()          // runs inside a save, before the store answers
}

func newAlertLater(b *alertBook) *alertLater {
	return &alertLater{b: b, failRows: map[string]bool{}, skipRows: map[string]bool{}}
}

func (l *alertLater) take(written []string, each func(id, itemID string, res assistantwire.NotifyResult, at time.Time)) {
	if l.b.locked {
		l.b.t.Error("the notifications log was asked with the inbox's lock held")
	}
	l.dropped = append(l.dropped, written...)
	l.answers = slices.DeleteFunc(l.answers, func(a laterAnswer) bool { return slices.Contains(written, a.id) })
	if each == nil {
		return
	}
	for _, a := range slices.Clone(l.answers) {
		each(a.id, a.itemID, a.res, a.at)
	}
}

func (l *alertLater) save(ctx context.Context, items []*alertItem) map[string]bool {
	if l.b.locked {
		l.b.t.Error("the items were saved with the inbox's lock held")
	}
	var asked, rows []string
	failed := map[string]bool{}
	for _, it := range items {
		asked = append(asked, it.id)
		if l.skipRows[it.id] {
			continue
		}
		rows = append(rows, it.id)
		if l.failRows[it.id] {
			failed[it.id] = true
		}
	}
	l.saves, l.only = append(l.saves, asked), append(l.only, NeedsYouAnswersOnly(ctx))
	if during := l.during; during != nil {
		l.during = nil
		during()
	}
	if l.noStore {
		return nil // as the inbox's save answers when nothing was written
	}
	NeedsYouAnswersWrote(ctx, failed, len(rows), func(i int) string { return rows[i] })
	return failed
}

// laterMissed reads an answer as the assistant's push grading does (pushgrade.Missed, which this package does not
// import): why no device took the push, "" when one did or the hub did not say.
func laterMissed(res assistantwire.NotifyResult) string {
	switch {
	case res.Queued:
		return "hub_away"
	case res.Held:
		return "held"
	case res.Reason == "muted" || res.Reason == "ln_notify_cooldown_10m":
		return res.Reason
	case res.Devices == nil || *res.Devices > 0:
		return ""
	case res.Kept > 0:
		return "kept"
	case res.Reason == "filtered":
		return "filtered"
	}
	return "no_device"
}

// pass runs one pass in mode with the later answers handed over.
func (l *alertLater) pass(mode string) {
	b := l.b
	RunNeedsYouAlerts(mode, ParseNeedsYouAlertQuietList(b.quiet), func() time.Time { b.sinceAsked++; return b.born },
		b.host().Replays(context.Background(), l.take, laterMissed, l.save))
}

// answer makes the log hold a final answer for the alert of item's messages up to of, learned now.
func (l *alertLater) answer(item, of string, res assistantwire.NotifyResult) (id string, at time.Time) {
	id, at = NeedsYouAlertID(item, of), time.Now().UTC()
	l.answers = append(l.answers, laterAnswer{id: id, itemID: item, res: res, at: at})
	return id, at
}

// laterEntries are the outcomes of the entries the item keeps, oldest first.
func (b *alertBook) laterEntries(id string) []string {
	var out []string
	if it := b.items[id]; it != nil && it.mark != nil {
		for _, d := range it.mark.state.Log {
			out = append(out, d.Outcome)
		}
	}
	return out
}

// queueAlert brings a direct chat in whose alert the outbox keeps for later: the item's entry says queued, under the
// alert's id. The hub answers the pushes after it as usual.
func queueAlert(b *alertBook, item string) (id string) {
	b.t.Helper()
	b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued
	b.put(alertChat(item, "larkx", "dm", nil))
	b.held, b.delivery = "", ""
	id = NeedsYouAlertID(item, "100")
	if d := b.lastDecision(item); d.Outcome != NeedsYouAlertQueued || d.PushID != id || d.NotificationID != id {
		b.t.Fatalf("%s: premise: decision %+v, want queued under %s", item, d, id)
	}
	return id
}

func laterQueued(t *testing.T) (*alertBook, *alertLater, string) {
	b := newAlertBook(t, NeedsYouAlertModeOn, "")
	return b, newAlertLater(b), queueAlert(b, "dm")
}

// handedToARoute is a final answer: the hub handed the push to one device route.
func handedToARoute() assistantwire.NotifyResult {
	return assistantwire.NotifyResult{OK: true, Devices: alertDevices(1)}
}

// The hub's final answer to a queued alert is written once, after the queued entry, under the same notification id
// and with the time the answer was learned. The queued entry stays. Each kind of answer says what it is: handed to a
// push channel only for a device count above zero, kept for an offline device, held back, not sent for no device or
// a drop, and not reported when the hub names no count. None says that a device received anything. The decision, the
// time of the last alert and the pushes asked for are as before, the item is saved in a save marked as one of later
// answers, and the answer is named as written.
func TestNeedsYouAlertLaterAnswerIsWrittenAfterTheQueuedEntry(t *testing.T) {
	for name, c := range map[string]struct {
		res          assistantwire.NotifyResult
		outcome, key string
		said         string
	}{
		"handed to a device route":       {res: handedToARoute(), outcome: NeedsYouAlertLaterSent, key: "alert_later_sent"},
		"kept for an offline device":     {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Kept: 1}, outcome: NeedsYouAlertLaterKept, key: "alert_later_kept", said: "kept"},
		"held back":                      {res: assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet_hours", Devices: alertDevices(0)}, outcome: NeedsYouAlertLaterHeld, key: "alert_later_held", said: "quiet_hours"},
		"held back with a device count":  {res: assistantwire.NotifyResult{OK: true, Held: true, Reason: "p1_briefing", Devices: alertDevices(1)}, outcome: NeedsYouAlertLaterHeld, key: "alert_later_held", said: "p1_briefing"},
		"no device takes it":             {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Reason: "no_device"}, outcome: NeedsYouAlertLaterNotSent, key: "alert_later_not_sent", said: "no_device"},
		"every device turned it off":     {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Reason: "filtered"}, outcome: NeedsYouAlertLaterNotSent, key: "alert_later_not_sent", said: "filtered"},
		"dropped by a mute":              {res: assistantwire.NotifyResult{OK: true, Reason: "muted", Devices: alertDevices(1)}, outcome: NeedsYouAlertLaterNotSent, key: "alert_later_not_sent", said: "muted"},
		"acknowledged, no device count":  {res: assistantwire.NotifyResult{OK: true}, outcome: NeedsYouAlertLaterUnknown, key: "alert_later_unknown", said: NeedsYouSaidDevicesUnreported},
		"dropped by a mute, not counted": {res: assistantwire.NotifyResult{OK: true, Reason: "muted"}, outcome: NeedsYouAlertLaterNotSent, key: "alert_later_not_sent", said: "muted"},
	} {
		t.Run(name, func(t *testing.T) {
			b, l, id := laterQueued(t)
			before := *b.items["dm"].mark
			queued := b.entries("dm")[0]
			_, at := l.answer("dm", "100", c.res)
			l.pass(NeedsYouAlertModeAnswers)

			entries := b.entries("dm")
			if len(entries) != 2 || entries[0] != queued {
				t.Fatalf("entries %+v, want the queued entry as it was and one after it", entries)
			}
			wantText := i18n.T(i18n.En, "assistant-inbox_chain."+c.key)
			_, wantDetail := NeedsYouAlertChainCopy(i18n.En, c.outcome, NeedsYouAlertDM, c.said, id)
			if got := entries[1]; got.text != wantText || got.detail != wantDetail || !got.at.Equal(at) {
				t.Fatalf("later entry %+v, want %q / %q at %s, the time the answer was learned", got, wantText, wantDetail, at)
			}
			if !strings.HasSuffix(entries[1].detail, id) || (c.said != "" && !strings.Contains(entries[1].detail, " · "+c.said+" · ")) {
				t.Fatalf("detail %q, want what the hub said (%q) and the notification's id", entries[1].detail, c.said)
			}
			for _, claim := range []string{"deliver", "received", "Alerted your devices"} {
				if strings.Contains(entries[1].text, claim) {
					t.Fatalf("later entry %q says %q: the hub's answer is no receipt from a device", entries[1].text, claim)
				}
			}
			if d := b.lastDecision("dm"); d.Outcome != c.outcome || d.Of != "100" || d.Reason != NeedsYouAlertDM || d.NotificationID != id || !d.stored {
				t.Fatalf("decision %+v, want %s for the queued entry's messages and reason, under %s, known to be stored", d, c.outcome, id)
			}
			after := *b.items["dm"].mark
			if after.Outcome() != before.Outcome() || after.Reason() != before.Reason() || after.Of() != before.Of() ||
				!after.AlertedAt().Equal(before.AlertedAt()) || after.NotificationID() != before.NotificationID() {
				t.Fatalf("the marker changed: %+v, was %+v", after.state, before.state)
			}
			if len(b.pushes) != 1 {
				t.Fatalf("%d pushes asked for, want the first one only", len(b.pushes))
			}
			if !slices.Equal(l.dropped, []string{id}) || len(l.saves) != 1 || !slices.Equal(l.saves[0], []string{"dm"}) || !l.only[0] {
				t.Fatalf("named as written %v, saves %v (marked %v), want the answer written and the item saved once in a marked save", l.dropped, l.saves, l.only)
			}
		})
	}
}

// How an answer is read does not rest on the word for why no device took it alone: without a device count above
// zero nothing is called handed to a push channel, whatever that word says, and an answer that settles nothing is no
// final one.
func TestNeedsYouAlertLaterReadsOnlyWhatTheAnswerProves(t *testing.T) {
	for name, c := range map[string]struct {
		res     assistantwire.NotifyResult
		missed  string
		outcome string
		final   bool
	}{
		"a count above zero":                {res: handedToARoute(), outcome: NeedsYouAlertLaterSent, final: true},
		"a count of zero and no word":       {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0)}, outcome: NeedsYouAlertLaterUnknown, final: true},
		"no count and no word":              {res: assistantwire.NotifyResult{OK: true}, outcome: NeedsYouAlertLaterUnknown, final: true},
		"a count of zero, kept":             {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Kept: 2}, missed: "kept", outcome: NeedsYouAlertLaterKept, final: true},
		"held":                              {res: assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet_hours"}, missed: "held", outcome: NeedsYouAlertLaterHeld, final: true},
		"no device":                         {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0)}, missed: "no_device", outcome: NeedsYouAlertLaterNotSent, final: true},
		"not acknowledged":                  {res: assistantwire.NotifyResult{Devices: alertDevices(1)}},
		"kept for later once more":          {res: assistantwire.NotifyResult{OK: true, Queued: true}, missed: "hub_away"},
		"the hub no longer knows the push":  {res: assistantwire.NotifyResult{OK: true, Unknown: true, Devices: alertDevices(1)}},
		"unknown and held is still unknown": {res: assistantwire.NotifyResult{OK: true, Unknown: true, Held: true}, missed: "held"},
	} {
		outcome, _, final := needsYouAlertLater(c.res, c.missed)
		if outcome != c.outcome || final != c.final {
			t.Errorf("%s: read as %q final=%v, want %q final=%v", name, outcome, final, c.outcome, c.final)
		}
	}
}

// An answer that settles nothing, or that is not a needs-you alert's for the item its record names, writes no entry
// and saves nothing. It is named as written so the log does not keep handing it over: it would never find an entry.
func TestNeedsYouAlertLaterAnswerThatFindsNoEntry(t *testing.T) {
	b, l, id := laterQueued(t)
	other := queueAlert(b, "other")
	now := time.Now().UTC()
	l.answers = []laterAnswer{
		{id: id, itemID: "dm", res: assistantwire.NotifyResult{OK: true, Unknown: true}, at: now},
		{id: "ntf_reminder_1", itemID: "dm", res: handedToARoute(), at: now},
		{id: other, itemID: "dm", res: handedToARoute(), at: now}, // another item's alert under this item
	}
	l.pass(NeedsYouAlertModeAnswers)
	if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued}) {
		t.Fatalf("dm keeps %v, want the queued entry alone", got)
	}
	if got := b.laterEntries("other"); !slices.Equal(got, []string{NeedsYouAlertQueued}) {
		t.Fatalf("other keeps %v, want the queued entry alone: its answer named another item", got)
	}
	if len(l.saves) != 0 || len(l.answers) != 0 || len(l.dropped) != 3 {
		t.Fatalf("saves %v, still held %v, named as written %v, want nothing saved and all three let go", l.saves, l.answers, l.dropped)
	}
}

// An answer whose item is not in the inbox, or whose item keeps no decision yet, writes nothing and is left with the
// log, which drops it when it is too old. Nothing fails.
func TestNeedsYouAlertLaterAnswerWhoseItemIsNotThere(t *testing.T) {
	b, l, _ := laterQueued(t)
	b.items["fresh"] = alertChat("fresh", "larkx", "dm", nil) // in the inbox, not decided yet
	l.answer("gone", "100", handedToARoute())
	l.answer("fresh", "100", handedToARoute())
	l.pass(NeedsYouAlertModeAnswers)
	if len(l.dropped) != 0 || len(l.answers) != 2 || len(l.saves) != 0 {
		t.Fatalf("named as written %v, still held %d, saves %v, want both left with the log and nothing saved", l.dropped, len(l.answers), l.saves)
	}
	if b.items["fresh"].mark != nil || len(b.laterEntries("dm")) != 1 {
		t.Fatalf("an answer without an entry to follow wrote something: fresh %+v, dm %v", b.items["fresh"].mark, b.laterEntries("dm"))
	}
}

// The answer can be learned before the pass that asked for the push writes the queued entry down. A pass that finds
// no queued entry leaves the answer with the log; the pass that writes the queued entry writes the answer's after
// it, and never before it: the later entry takes the queued entry's time when the answer's is earlier.
func TestNeedsYouAlertLaterAnswerLearnedBeforeTheQueuedEntry(t *testing.T) {
	b := newAlertBook(t, NeedsYouAlertModeOn, "")
	l := newAlertLater(b)
	b.items["dm"] = alertChat("dm", "larkx", "dm", nil)
	id := NeedsYouAlertID("dm", "100")
	learned := time.Now().UTC().Add(-time.Second)
	l.answers = []laterAnswer{{id: id, itemID: "dm", res: handedToARoute(), at: learned}}

	l.pass(NeedsYouAlertModeAnswers) // the outbox settled before the item was decided
	if b.items["dm"].mark != nil || len(l.dropped) != 0 || len(l.answers) != 1 {
		t.Fatalf("before the queued entry: marker %+v, named as written %v, want the answer left with the log", b.items["dm"].mark, l.dropped)
	}

	b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued
	l.pass(NeedsYouAlertModeOn) // decides the item, asks for the push, writes it down as queued, then the answer
	if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent}) {
		t.Fatalf("entries %v, want queued and then the later answer", got)
	}
	entries := b.entries("dm")
	if entries[1].at.Before(entries[0].at) || !entries[1].at.Equal(entries[0].at) {
		t.Fatalf("later entry at %s, queued at %s: want the queued entry's time for an answer learned before it", entries[1].at, entries[0].at)
	}
	if len(b.pushes) != 1 || !slices.Equal(l.dropped, []string{id}) {
		t.Fatalf("%d pushes, named as written %v, want one push and the answer written once", len(b.pushes), l.dropped)
	}
}

// The same answer handed over again, after its entry was stored, writes nothing more and saves nothing: it is named
// as written at once.
func TestNeedsYouAlertLaterAnswerRepeated(t *testing.T) {
	b, l, id := laterQueued(t)
	l.answer("dm", "100", handedToARoute())
	l.pass(NeedsYouAlertModeAnswers)
	for range 2 {
		l.answer("dm", "100", assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Reason: "no_device"}) // a repeat, with another answer
		l.pass(NeedsYouAlertModeAnswers)
	}
	if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent}) {
		t.Fatalf("entries %v, want the first answer's entry alone after the queued one", got)
	}
	if len(l.saves) != 1 || !slices.Equal(l.dropped, []string{id, id, id}) || len(b.pushes) != 1 {
		t.Fatalf("saves %v, named as written %v, %d pushes, want one save, each repeat let go, one push", l.saves, l.dropped, len(b.pushes))
	}
}

// ageLaterEntry makes the item's later entry one whose save was last tried long enough ago to be tried again.
func ageLaterEntry(b *alertBook, item string) {
	log := b.items[item].mark.state.Log
	log[len(log)-1].tried = time.Now().UTC().Add(-2 * needsYouAlertLaterRetry)
}

// A save that fails leaves the answer with the log. The entry is in the item and is not written again; the pass that
// the failed save's own announcement starts neither saves nor confirms, so a store that is down does not make each
// failed save start the next. A pass that something else starts later saves the item again, and only when the store
// took the row is the answer named as written. No push is asked for at any point.
func TestNeedsYouAlertLaterAnswerWhoseSaveFailed(t *testing.T) {
	b, l, id := laterQueued(t)
	l.answer("dm", "100", handedToARoute())
	l.failRows["dm"] = true
	l.pass(NeedsYouAlertModeAnswers)
	want := []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent}
	if got := b.laterEntries("dm"); !slices.Equal(got, want) || len(l.saves) != 1 || len(l.dropped) != 0 || len(l.answers) != 1 {
		t.Fatalf("after the failed save: entries %v, saves %v, named as written %v, want the entry kept in the item and the answer left with the log", got, l.saves, l.dropped)
	}
	if b.lastDecision("dm").stored {
		t.Fatal("an entry whose save failed is called stored")
	}
	// The passes that follow at once: the one the save's announcement starts, and a full one for an inbox change.
	l.pass(NeedsYouAlertModeAnswers)
	l.pass(NeedsYouAlertModeOn)
	if got := b.laterEntries("dm"); !slices.Equal(got, want) || len(l.saves) != 1 || len(l.dropped) != 0 {
		t.Fatalf("right after the failed save: entries %v, saves %v, named as written %v, want no second entry, no second save and nothing confirmed", got, l.saves, l.dropped)
	}
	// Later, with the store still down: saved again, still not confirmed, still one entry.
	ageLaterEntry(b, "dm")
	l.pass(NeedsYouAlertModeAnswers)
	if got := b.laterEntries("dm"); !slices.Equal(got, want) || len(l.saves) != 2 || len(l.dropped) != 0 {
		t.Fatalf("retry with the store down: entries %v, saves %v, named as written %v", got, l.saves, l.dropped)
	}
	// Later again, the store is back.
	ageLaterEntry(b, "dm")
	delete(l.failRows, "dm")
	l.pass(NeedsYouAlertModeAnswers)
	if got := b.laterEntries("dm"); !slices.Equal(got, want) || len(l.saves) != 3 || !slices.Equal(l.dropped, []string{id}) || len(l.answers) != 0 {
		t.Fatalf("retry the store took: entries %v, saves %v, named as written %v, want the one entry stored and the answer let go", got, l.saves, l.dropped)
	}
	if !b.lastDecision("dm").stored || len(b.pushes) != 1 {
		t.Fatalf("stored=%v with %d pushes, want the entry known to be stored and no push but the first", b.lastDecision("dm").stored, len(b.pushes))
	}
}

// One save for two items of which the store takes one: only that item's answer is named as written. The other stays
// with the log and is confirmed by a later save, with one entry each throughout.
func TestNeedsYouAlertLaterAnswersPartlySaved(t *testing.T) {
	b := newAlertBook(t, NeedsYouAlertModeOn, "")
	l := newAlertLater(b)
	first, second := queueAlert(b, "first"), queueAlert(b, "second")
	l.answer("first", "100", handedToARoute())
	l.answer("second", "100", assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Kept: 1})
	l.failRows["second"] = true
	l.pass(NeedsYouAlertModeAnswers)
	if len(l.saves) != 1 || !slices.Equal(l.saves[0], []string{"first", "second"}) || !slices.Equal(l.dropped, []string{first}) {
		t.Fatalf("saves %v, named as written %v, want one save of both and only the stored item's answer let go", l.saves, l.dropped)
	}
	if len(l.answers) != 1 || l.answers[0].id != second {
		t.Fatalf("still held %+v, want the answer whose row failed", l.answers)
	}
	if !b.lastDecision("first").stored || b.lastDecision("second").stored {
		t.Fatalf("stored: first %v, second %v, want only the first", b.lastDecision("first").stored, b.lastDecision("second").stored)
	}
	ageLaterEntry(b, "second")
	delete(l.failRows, "second")
	l.pass(NeedsYouAlertModeAnswers)
	if len(l.saves) != 2 || !slices.Equal(l.saves[1], []string{"second"}) || !slices.Equal(l.dropped, []string{first, second}) {
		t.Fatalf("after the retry: saves %v, named as written %v, want the second item alone saved again and its answer let go", l.saves, l.dropped)
	}
	for item, want := range map[string]string{"first": NeedsYouAlertLaterSent, "second": NeedsYouAlertLaterKept} {
		if got := b.laterEntries(item); !slices.Equal(got, []string{NeedsYouAlertQueued, want}) {
			t.Errorf("%s keeps %v, want queued and one %s", item, got, want)
		}
	}
	if len(b.pushes) != 2 {
		t.Fatalf("%d pushes, want the two first ones only", len(b.pushes))
	}
}

// A save that reports nothing for the item confirms nothing, whatever it returns: one with no store, and one that
// left the item out because it is no longer the inbox's. The answer stays with the log.
func TestNeedsYouAlertLaterAnswerWhoseSaveReportsNothing(t *testing.T) {
	for name, prepare := range map[string]func(l *alertLater){
		"no store":         func(l *alertLater) { l.noStore = true },
		"the item skipped": func(l *alertLater) { l.skipRows["dm"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			b, l, _ := laterQueued(t)
			prepare(l)
			l.answer("dm", "100", handedToARoute())
			l.pass(NeedsYouAlertModeAnswers)
			if len(l.saves) != 1 || len(l.dropped) != 0 || len(l.answers) != 1 || b.lastDecision("dm").stored {
				t.Fatalf("saves %v, named as written %v, stored %v, want the save tried and nothing confirmed", l.saves, l.dropped, b.lastDecision("dm").stored)
			}
			if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent}) {
				t.Fatalf("entries %v, want the later entry in the item", got)
			}
		})
	}
}

// Two passes at once: the second runs while the first is saving. It finds the entry in the item, writes no second
// one, saves nothing and confirms nothing; the first names the answer as written when its save is known to be stored.
func TestNeedsYouAlertLaterAnswerSeenByTwoPasses(t *testing.T) {
	b, l, id := laterQueued(t)
	l.answer("dm", "100", handedToARoute())
	var during []string
	l.during = func() {
		l.pass(NeedsYouAlertModeAnswers)
		l.pass(NeedsYouAlertModeOn)
		during = slices.Clone(l.dropped)
	}
	l.pass(NeedsYouAlertModeAnswers)
	if len(during) != 0 {
		t.Fatalf("a pass that ran during the save named %v as written", during)
	}
	if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent}) {
		t.Fatalf("entries %v, want one later entry", got)
	}
	if len(l.saves) != 1 || !slices.Equal(l.dropped, []string{id}) || len(b.pushes) != 1 {
		t.Fatalf("saves %v, named as written %v, %d pushes, want one save, one confirmation and one push", l.saves, l.dropped, len(b.pushes))
	}
}

// A pass that only writes down later answers decides nothing: an item that waits to be decided is left for the pass
// its own change starts, no push is asked for and the alert's period is not read. With no answer to write, it reads
// no item at all. The item is decided as usual by the next full pass.
func TestNeedsYouAlertAnswersOnlyPassDecidesNothing(t *testing.T) {
	b, l, id := laterQueued(t)
	b.items["waiting"] = alertChat("waiting", "larkx", "dm", nil) // due, not decided yet
	asked := b.sinceAsked

	l.pass(NeedsYouAlertModeAnswers) // an outbox batch that settled no alert
	if b.items["waiting"].mark != nil || len(b.pushes) != 1 || b.sinceAsked != asked || len(l.saves) != 0 {
		t.Fatalf("a batch with no answer: waiting %+v, %d pushes, period asked %d times, saves %v", b.items["waiting"].mark, len(b.pushes), b.sinceAsked-asked, l.saves)
	}

	l.answer("dm", "100", handedToARoute())
	l.pass(NeedsYouAlertModeAnswers)
	if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent}) || !slices.Equal(l.dropped, []string{id}) {
		t.Fatalf("entries %v, named as written %v, want the answer written", got, l.dropped)
	}
	if b.items["waiting"].mark != nil || len(b.pushes) != 1 || b.sinceAsked != asked {
		t.Fatalf("the answers-only pass decided: waiting %+v, %d pushes, period asked %d times", b.items["waiting"].mark, len(b.pushes), b.sinceAsked-asked)
	}

	l.pass(NeedsYouAlertModeOn) // an inbox change
	if b.items["waiting"].mark == nil || len(b.pushes) != 2 {
		t.Fatalf("the next full pass: waiting %+v, %d pushes, want it decided and pushed once", b.items["waiting"].mark, len(b.pushes))
	}
}

// The mode of a pass that is only to write down later answers is its own, unless the alert is off.
func TestNeedsYouAlertPassMode(t *testing.T) {
	for _, c := range []struct {
		raw         string
		answersOnly bool
		want        string
	}{
		{"on", false, NeedsYouAlertModeOn},
		{"record", false, NeedsYouAlertModeRecord},
		{"", false, NeedsYouAlertModeOff},
		{"on", true, NeedsYouAlertModeAnswers},
		{"record", true, NeedsYouAlertModeAnswers},
		{"", true, NeedsYouAlertModeOff},
		{"answers", false, NeedsYouAlertModeOff}, // no environment names it
		{"answers", true, NeedsYouAlertModeOff},
	} {
		if got := NeedsYouAlertPassMode(c.raw, c.answersOnly); got != c.want {
			t.Errorf("NeedsYouAlertPassMode(%q, %v) = %q, want %q", c.raw, c.answersOnly, got, c.want)
		}
	}
}

// The later entry starts no quiet time and ends none: the next message of the item is decided as it would have been
// without it. A queued alert rang nobody, so the next message alerts, whatever the later answer said.
func TestNeedsYouAlertLaterAnswerLeavesTheNextMessageAsItWas(t *testing.T) {
	b, l, _ := laterQueued(t)
	l.answer("dm", "100", handedToARoute())
	l.pass(NeedsYouAlertModeAnswers)
	b.answer = &assistantwire.NotifyResult{OK: true, Devices: alertDevices(1)}
	b.next("dm", "101")
	b.checkDecisions("101", map[string]alertWant{"dm": {NeedsYouAlertSent, NeedsYouAlertDM}})
	if got := b.laterEntries("dm"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertLaterSent, NeedsYouAlertSent}) || len(b.pushes) != 2 {
		t.Fatalf("entries %v with %d pushes, want the next message alerted on its own", got, len(b.pushes))
	}
}

// A queued alert whose record no store took names no notification in its entry. Once the record is saved and the log
// hands the answer over, the later entry is found by the id the push was asked for under, which no entry showed, and
// names the notification.
func TestNeedsYouAlertLaterAnswerForARecordSavedLater(t *testing.T) {
	b := newAlertBook(t, NeedsYouAlertModeOn, "")
	l := newAlertLater(b)
	b.storeDown = true
	b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued
	b.put(alertChat("dm", "larkx", "dm", nil))
	id := NeedsYouAlertID("dm", "100")
	b.wantRecordUnconfirmed("dm", NeedsYouAlertQueued, "hub_away")
	if d := b.lastDecision("dm"); d.PushID != id {
		t.Fatalf("queued decision %+v, want the push's id kept unseen", d)
	}
	l.answer("dm", "100", handedToARoute())
	l.pass(NeedsYouAlertModeAnswers)
	entries := b.entries("dm")
	if len(entries) != 2 || strings.Contains(entries[0].detail, id) || !strings.HasSuffix(entries[1].detail, id) {
		t.Fatalf("entries %+v, want the queued one still naming no notification and the later one naming %s", entries, id)
	}
}

// A group mention decided message by message: the later entry takes the queued entry's messages and reason, and the
// verdicts kept for the mentions are as they were.
func TestNeedsYouMentionLaterAnswer(t *testing.T) {
	b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
	l := newAlertLater(b)
	b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued
	b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
	b.wantDecision("g", "100", NeedsYouAlertQueued, NeedsYouAlertMention, 1)
	verdicts := b.verdicts("g")
	id := NeedsYouAlertID("g", "m1")
	l.answers = []laterAnswer{{id: id, itemID: "g", res: handedToARoute(), at: time.Now().UTC()}}
	l.pass(NeedsYouAlertModeAnswers)
	if d := b.lastDecision("g"); d.Outcome != NeedsYouAlertLaterSent || d.Reason != NeedsYouAlertMention || d.Of != "100" || d.NotificationID != id {
		t.Fatalf("later decision %+v, want handed to a push channel for the mention under %s", d, id)
	}
	b.wantVerdicts("g", verdicts)
	b.wantDecision("g", "100", NeedsYouAlertQueued, NeedsYouAlertMention, 1)
}

// What is stored with the item carries the id the push was asked for under, for the later answer to find, and
// nothing of what this process knows of a save.
func TestNeedsYouAlertLaterStoredForm(t *testing.T) {
	b, l, id := laterQueued(t)
	l.answer("dm", "100", handedToARoute())
	l.pass(NeedsYouAlertModeAnswers)
	raw, err := json.Marshal(b.items["dm"].mark)
	if err != nil {
		t.Fatalf("marshal the marker: %v", err)
	}
	if got := strings.Count(string(raw), `"push_id":"`+id+`"`); got != 2 {
		t.Fatalf("stored marker %s names the push %d times, want once per entry", raw, got)
	}
	for _, key := range []string{"stored", "tried"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("stored marker %s carries %q", raw, key)
		}
	}
	var back NeedsYouAlertMark
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("read the marker back: %v", err)
	}
	if queued, later := back.laterEntry(id); queued != 0 || later != 1 || back.state.Log[later].stored {
		t.Fatalf("read back: queued at %d, later at %d, stored %v, want both found and nothing known of a save", queued, later, back.state.Log[later].stored)
	}
}

// A save of later answers is marked for as long as it runs: the inbox reports what its store took into it and starts
// no deciding pass for the change it announces. Any other context, and the same one once the save is over, is none.
func TestNeedsYouAnswersSaveContext(t *testing.T) {
	if NeedsYouAnswersOnly(context.Background()) {
		t.Fatal("a plain context is called a save of later answers")
	}
	NeedsYouAnswersWrote(context.Background(), nil, 1, func(int) string { return "dm" }) // does nothing, and does not fail
	save := &needsYouAnswersSave{wrote: map[string]bool{}}
	ctx := context.WithValue(context.Background(), needsYouAnswersKey{}, save)
	if !NeedsYouAnswersOnly(ctx) {
		t.Fatal("the save's context is not called one")
	}
	rows := []string{"a", "b", "c"}
	NeedsYouAnswersWrote(ctx, map[string]bool{"b": true}, len(rows), func(i int) string { return rows[i] })
	if !save.wrote["a"] || save.wrote["b"] || !save.wrote["c"] {
		t.Fatalf("wrote %v, want the rows the store took and not the failed one", save.wrote)
	}
	save.mu.Lock()
	save.over = true
	save.mu.Unlock()
	NeedsYouAnswersWrote(ctx, nil, 1, func(int) string { return "late" })
	if NeedsYouAnswersOnly(ctx) || save.wrote["late"] {
		t.Fatalf("after the save is over: marked %v, wrote %v", NeedsYouAnswersOnly(ctx), save.wrote)
	}
}

// twoQueuedMentions is a group whose two mentions, one after the other, were both kept for later: the item keeps two
// queued entries under two notification ids.
func twoQueuedMentions(t *testing.T) (b *alertBook, l *alertLater, first, second string) {
	b = mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
	b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued
	b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
	b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague))
	b.held, b.delivery = "", ""
	first, second = NeedsYouAlertID("g", "m1"), NeedsYouAlertID("g", "m2")
	if got := b.laterEntries("g"); !slices.Equal(got, []string{NeedsYouAlertQueued, NeedsYouAlertQueued}) || len(b.pushes) != 2 {
		t.Fatalf("premise: entries %v with %d pushes, want two queued alerts of one item", got, len(b.pushes))
	}
	l = newAlertLater(b)
	now := time.Now().UTC()
	l.answers = []laterAnswer{
		{id: first, itemID: "g", res: handedToARoute(), at: now},
		{id: second, itemID: "g", res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Reason: "no_device"}, at: now},
	}
	return b, l, first, second
}

// wantTwoLaterEntries checks that the item keeps one later entry for each of its two queued alerts, each under its
// own notification id and for its own queued entry's messages, and that no push was asked for beyond the first two.
func wantTwoLaterEntries(t *testing.T, b *alertBook, first, second string) {
	t.Helper()
	want := []string{NeedsYouAlertQueued, NeedsYouAlertQueued, NeedsYouAlertLaterSent, NeedsYouAlertLaterNotSent}
	if got := b.laterEntries("g"); !slices.Equal(got, want) {
		t.Fatalf("entries %v, want %v: one later entry for each answer", got, want)
	}
	log := b.items["g"].mark.state.Log
	if log[2].NotificationID != first || log[2].Of != "100" || log[3].NotificationID != second || log[3].Of != "101" {
		t.Fatalf("later entries %+v and %+v, want each under its own id and for its own queued entry's messages", log[2], log[3])
	}
	if len(b.pushes) != 2 {
		t.Fatalf("%d pushes, want the two first ones only", len(b.pushes))
	}
}

// Two answers for two alerts of the same item, in one pass: each gets its own entry and its own confirmation, and
// the item is saved, and so announced as changed, once. The verdicts kept for the mentions are as they were.
func TestNeedsYouAlertTwoLaterAnswersOfOneItemAreSavedOnce(t *testing.T) {
	b, l, first, second := twoQueuedMentions(t)
	verdicts := b.verdicts("g")
	l.pass(NeedsYouAlertModeAnswers)
	wantTwoLaterEntries(t, b, first, second)
	if len(l.saves) != 1 || !slices.Equal(l.saves[0], []string{"g"}) {
		t.Fatalf("saves %v, want the item saved once for both answers", l.saves)
	}
	if !slices.Equal(l.dropped, []string{first, second}) || len(l.answers) != 0 {
		t.Fatalf("named as written %v, still held %d, want both answers confirmed by the one row", l.dropped, len(l.answers))
	}
	log := b.items["g"].mark.state.Log
	if !log[2].stored || !log[3].stored {
		t.Fatalf("stored: %v and %v, want both entries known to be stored", log[2].stored, log[3].stored)
	}
	b.wantVerdicts("g", verdicts)
}

// The one save for two answers of an item fails: neither answer is confirmed and both stay with the log. A later
// pass saves the item again, once, and confirms both, also when only one of the two entries is due for another try:
// the row the store took holds both. No entry is written twice and no push is asked for.
func TestNeedsYouAlertTwoLaterAnswersOfOneItemWhoseSaveFailed(t *testing.T) {
	for name, due := range map[string][]int{"both entries due again": {2, 3}, "one entry due again": {2}} {
		t.Run(name, func(t *testing.T) {
			b, l, first, second := twoQueuedMentions(t)
			l.failRows["g"] = true
			l.pass(NeedsYouAlertModeAnswers)
			wantTwoLaterEntries(t, b, first, second)
			if len(l.saves) != 1 || !slices.Equal(l.saves[0], []string{"g"}) || len(l.dropped) != 0 || len(l.answers) != 2 {
				t.Fatalf("after the failed save: saves %v, named as written %v, still held %d, want one save and both answers kept", l.saves, l.dropped, len(l.answers))
			}
			l.pass(NeedsYouAlertModeAnswers) // at once: nothing is saved again and nothing confirmed
			if len(l.saves) != 1 || len(l.dropped) != 0 {
				t.Fatalf("right after the failed save: saves %v, named as written %v", l.saves, l.dropped)
			}
			for _, i := range due {
				b.items["g"].mark.state.Log[i].tried = time.Now().UTC().Add(-2 * needsYouAlertLaterRetry)
			}
			delete(l.failRows, "g")
			l.pass(NeedsYouAlertModeAnswers)
			wantTwoLaterEntries(t, b, first, second)
			if len(l.saves) != 2 || !slices.Equal(l.saves[1], []string{"g"}) {
				t.Fatalf("saves %v, want the item saved once more", l.saves)
			}
			if got := slices.Sorted(slices.Values(l.dropped)); !slices.Equal(got, slices.Sorted(slices.Values([]string{first, second}))) || len(l.answers) != 0 {
				t.Fatalf("named as written %v, still held %d, want both answers confirmed by the row the store took", l.dropped, len(l.answers))
			}
			l.pass(NeedsYouAlertModeAnswers) // nothing left to do
			if len(l.saves) != 2 {
				t.Fatalf("saves %v, want none after both answers were confirmed", l.saves)
			}
		})
	}
}

// The wording in the three languages says what the hub answered and that it is a confirmed result. It never says
// that a device received the alert.
func TestNeedsYouAlertLaterCopy(t *testing.T) {
	for key, want := range map[string]map[i18n.Lang]string{
		"alert_later_sent": {
			i18n.En:     "Queued alert's result confirmed: handed to the push channel",
			i18n.ZhHans: "排队提醒的结果已确认：已交给推送通道",                  // i18n-ignore
			i18n.Ja:     "待機していた通知の結果を確認しました：プッシュ配信経路に引き渡しました", // i18n-ignore
		},
		"alert_later_kept": {
			i18n.En:     "Queued alert's result confirmed: kept for a device that is offline",
			i18n.ZhHans: "排队提醒的结果已确认：已为离线设备保留",                     // i18n-ignore
			i18n.Ja:     "待機していた通知の結果を確認しました：オフラインのデバイス用に保持されています", // i18n-ignore
		},
		"alert_later_held": {
			i18n.En:     "Queued alert's result confirmed: held back",
			i18n.ZhHans: "排队提醒的结果已确认：被压住",             // i18n-ignore
			i18n.Ja:     "待機していた通知の結果を確認しました：保留されました", // i18n-ignore
		},
		"alert_later_not_sent": {
			i18n.En:     "Queued alert's result confirmed: not sent",
			i18n.ZhHans: "排队提醒的结果已确认：未发出",                // i18n-ignore
			i18n.Ja:     "待機していた通知の結果を確認しました：送信されませんでした", // i18n-ignore
		},
		"alert_later_unknown": {
			i18n.En:     "Queued alert was accepted, where it went was not reported",
			i18n.ZhHans: "排队提醒已被受理，去向未上报",                    // i18n-ignore
			i18n.Ja:     "待機していた通知は受け付けられましたが、行き先は報告されていません", // i18n-ignore
		},
	} {
		for lang, text := range want {
			if got := i18n.T(lang, "assistant-inbox_chain."+key); got != text {
				t.Errorf("%s %s: %q, want %q", key, lang, got, text)
			}
			for _, claim := range []string{"delivered", "received", "送达", "收到", "届きました"} { // i18n-ignore
				if strings.Contains(text, claim) {
					t.Errorf("%s %s: %q says %q", key, lang, text, claim)
				}
			}
		}
	}
}
