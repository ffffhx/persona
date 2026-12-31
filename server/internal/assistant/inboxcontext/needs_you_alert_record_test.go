package inboxcontext

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// alertRecordUnconfirmed is what a chain entry says in place of a notification id when the alert's record is not
// known to be saved.
var alertRecordUnconfirmed = i18n.T(i18n.En, "assistant-inbox_chain.alert_record_unconfirmed")

// lastDecision is the newest decision the item's marker keeps.
func (b *alertBook) lastDecision(id string) needsYouAlertDecision {
	b.t.Helper()
	it := b.items[id]
	if it == nil || it.mark == nil || len(it.mark.state.Log) == 0 {
		b.t.Fatalf("%s keeps no decision: %+v", id, it)
	}
	return it.mark.state.Log[len(it.mark.state.Log)-1]
}

// wantRecordUnconfirmed checks that the item's newest decision names no notification and says that the record is not
// confirmed as saved, beside what the hub said of the push.
func (b *alertBook) wantRecordUnconfirmed(id, outcome, said string) {
	b.t.Helper()
	d := b.lastDecision(id)
	if d.Outcome != outcome || d.NotificationID != "" || strings.Contains(d.Detail, "inbox-needs-you-") {
		b.t.Fatalf("%s: decision %+v, want %s that names no notification", id, d, outcome)
	}
	if !strings.HasSuffix(d.Detail, " · "+alertRecordUnconfirmed) || (said != "" && !strings.Contains(d.Detail, " · "+said+" · ")) {
		b.t.Fatalf("%s: detail %q, want what the hub said (%q) and then %q", id, d.Detail, said, alertRecordUnconfirmed)
	}
}

// What became of the push and what became of its record are written down apart. A push whose record no store took
// keeps its own outcome and its own effect on the next message, as when the record is saved; the chain entry names
// no notification id, since none may be found, and says that the record is not confirmed as saved. The push is not
// asked for again for the same messages, in the same pass or a later one.
func TestNeedsYouAlertWhoseRecordWasNotSaved(t *testing.T) {
	for name, c := range map[string]struct {
		prepare       func(b *alertBook)
		outcome, said string
		rang          bool
	}{
		"a device took it":                    {prepare: func(b *alertBook) { b.answer = &assistantwire.NotifyResult{OK: true, Devices: alertDevices(1)} }, outcome: NeedsYouAlertSent, rang: true},
		"kept for the hub that is away":       {prepare: func(b *alertBook) { b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued }, outcome: NeedsYouAlertQueued, said: "hub_away"},
		"the hub did not say where it went":   {prepare: func(b *alertBook) { b.answer = &assistantwire.NotifyResult{OK: true} }, outcome: NeedsYouAlertUnknown, said: NeedsYouSaidDevicesUnreported, rang: true},
		"the hub no longer knows of the push": {prepare: func(b *alertBook) { b.delivery, b.said = NeedsYouDeliveryUnknown, NeedsYouSaidUnknownAtHub }, outcome: NeedsYouAlertUnknown, said: NeedsYouSaidUnknownAtHub, rang: true},
	} {
		t.Run(name, func(t *testing.T) {
			// With the record saved: the entry names the notification, and nothing is said of the record.
			saved := newAlertBook(t, "on", "")
			c.prepare(saved)
			saved.put(alertChat("dm", "larkx", "dm", nil))
			id := NeedsYouAlertID("dm", "100")
			if d := saved.lastDecision("dm"); d.Outcome != c.outcome || d.NotificationID != id || !strings.HasSuffix(d.Detail, " · "+id) ||
				strings.Contains(d.Detail, alertRecordUnconfirmed) {
				t.Fatalf("saved record: decision %+v, want %s naming %s", d, c.outcome, id)
			}

			// With the record not saved: the same outcome and the same quiet time, no id.
			b := newAlertBook(t, "on", "")
			c.prepare(b)
			b.storeDown = true
			b.put(alertChat("dm", "larkx", "dm", nil))
			mark := b.decided("dm", "100")
			if mark.Outcome() != c.outcome || mark.Reason() != NeedsYouAlertDM || c.rang == mark.AlertedAt().IsZero() {
				t.Fatalf("marker %+v, want %s/dm, rang %v", mark, c.outcome, c.rang)
			}
			b.wantRecordUnconfirmed("dm", c.outcome, c.said)
			if len(b.pushes) != 1 || b.saved["dm"] == 0 {
				t.Fatalf("pushes %d, saves %d, want one push and the decision saved", len(b.pushes), b.saved["dm"])
			}
			// The pass again on the same messages: nothing is decided or asked for again.
			b.pass()
			if entries := b.entries("dm"); len(entries) != 1 || len(b.pushes) != 1 {
				t.Fatalf("after a second pass: %d entries, %d pushes, want one of each", len(entries), len(b.pushes))
			}
		})
	}
}

// The same request made again while its record is held unsaved is refused as a repeat and is not told that a record
// can be found; once a later write saves the record, a repeat names it.
func TestNeedsYouAlertRepeatOfAnUnsavedRecord(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.storeDown = true
	b.put(alertChat("dm", "larkx", "dm", nil))
	id := NeedsYouAlertID("dm", "100")
	b.wantRecordUnconfirmed("dm", NeedsYouAlertSent, "")

	// The item's marker is lost (as an item that is made again): the alert is decided again under the same id.
	b.items["dm"].mark = nil
	b.pass()
	if mark := b.decided("dm", "100"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertDuplicate || len(b.pushes) != 1 {
		t.Fatalf("repeat with the record unsaved: %+v with %d pushes, want a duplicate and no second push", mark, len(b.pushes))
	}
	b.wantRecordUnconfirmed("dm", NeedsYouAlertSkipped, NeedsYouSaidClaimedBefore)

	// A later write of the log saves the record: the next repeat is a duplicate of a record that can be found.
	clear(b.unsaved)
	b.items["dm"].mark = nil
	b.pass()
	if d := b.lastDecision("dm"); d.Outcome != NeedsYouAlertSkipped || d.Reason != NeedsYouAlertDuplicate || d.NotificationID != id ||
		!strings.HasSuffix(d.Detail, " · "+id) || strings.Contains(d.Detail, alertRecordUnconfirmed) || len(b.pushes) != 1 {
		t.Fatalf("repeat once the record is saved: %+v with %d pushes, want a duplicate naming %s", d, len(b.pushes), id)
	}
}

// A restart forgets the claims of the process: with the record never stored, only the item's marker stands between
// the alert and a second push, and it does. The decision read back still names no notification.
func TestNeedsYouAlertWithAnUnsavedRecordAfterARestart(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.storeDown = true
	b.put(alertChat("dm", "larkx", "dm", nil))
	b.claimed, b.unsaved, b.storeDown = map[string]bool{}, map[string]bool{}, false // the new process: no claim, no record
	b.pass()
	if entries := b.entries("dm"); len(entries) != 1 || len(b.pushes) != 1 {
		t.Fatalf("after a restart: %d entries, %d pushes, want the one decision and no second push", len(entries), len(b.pushes))
	}
	b.wantRecordUnconfirmed("dm", NeedsYouAlertSent, "")
}

// A group mention decided message by message: the mention keeps the verdict of its push whatever became of the
// record, a message that follows asks for nothing, and the chain names no notification.
func TestNeedsYouMentionWhoseRecordWasNotSaved(t *testing.T) {
	for name, c := range map[string]struct {
		prepare                func(b *alertBook)
		outcome, said, verdict string
	}{
		"a device took it":              {prepare: func(b *alertBook) { b.delivery = NeedsYouDeliverySent }, outcome: NeedsYouAlertSent, verdict: NeedsYouDeliverySent},
		"kept for the hub that is away": {prepare: func(b *alertBook) { b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued }, outcome: NeedsYouAlertQueued, said: "hub_away", verdict: NeedsYouDeliveryQueued},
		"the hub no longer knows of it": {prepare: func(b *alertBook) { b.delivery, b.said = NeedsYouDeliveryUnknown, NeedsYouSaidUnknownAtHub }, outcome: NeedsYouAlertUnknown, said: NeedsYouSaidUnknownAtHub, verdict: NeedsYouDeliveryUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
			c.prepare(b)
			b.storeDown = true
			b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
			b.wantDecision("g", "100", c.outcome, NeedsYouAlertMention, 1)
			b.wantVerdicts("g", map[string]string{"m1": c.verdict})
			b.wantRecordUnconfirmed("g", c.outcome, c.said)

			b.held, b.delivery, b.said = "", "", ""
			b.next("g", "101")
			b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)
		})
	}
}

// The wording in the three languages says that the record is not confirmed as saved, and does not say that it was
// lost or that the alert failed.
func TestNeedsYouAlertRecordUnconfirmedCopy(t *testing.T) {
	for lang, want := range map[i18n.Lang]string{
		i18n.En:     "Notification record not confirmed as saved",
		i18n.ZhHans: "通知记录未确认保存",         // i18n-ignore
		i18n.Ja:     "通知記録の保存は確認できていません", // i18n-ignore
	} {
		if got := i18n.T(lang, "assistant-inbox_chain.alert_record_unconfirmed"); got != want {
			t.Errorf("%s: %q, want %q", lang, got, want)
		}
	}
}
