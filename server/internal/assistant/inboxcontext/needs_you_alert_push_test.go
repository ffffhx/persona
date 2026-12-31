package inboxcontext

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// What became of an alert's push, as the chain entry and the notifications log's record say it. Every input here is
// made up: answers of the hub's as the assistant's push entry hands them over, and a fake notifications log.

func alertDevices(n int) *int { return &n }

// alertUnanswered makes the fake inbox's next request to the hub one that is never answered and cannot be kept.
func alertUnanswered(b *alertBook) {
	b.failNext, b.delivery, b.said = 1, NeedsYouDeliveryUnknown, NeedsYouSaidUnanswered
}

// Each answer is told apart: a device took the push, the hub did not say, the hub no longer knows, the push is kept
// for later, a rule kept it back, nothing takes it, the request was refused, the request was never answered. The
// request's outcome, which the item-level rule goes by, is what it always was.
func TestNeedsYouAlertPushed(t *testing.T) {
	n := assistantwire.Notification{ID: "inbox-needs-you-item-1-abc", Title: "Needs you: Example chat", Body: "Ann: hello"}
	refusal, dropped := errors.New("refused"), errors.New("the link dropped")
	for name, c := range map[string]struct {
		err     error
		refused bool
		res     assistantwire.NotifyResult
		missed  string // why the push reached no device, as the assistant's push grading says it
		// outcome is the request's; said, delivery and shown what is written down.
		outcome, said, delivery, shown string
		recHeld, recFailed             bool
	}{
		"a device took it": {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(2)},
			outcome: NeedsYouAlertSent, delivery: NeedsYouDeliverySent, shown: NeedsYouAlertSent},
		"the hub did not say whether a device got it": {res: assistantwire.NotifyResult{OK: true},
			outcome: NeedsYouAlertSent, said: NeedsYouSaidDevicesUnreported, delivery: NeedsYouDeliveryUnknown, shown: NeedsYouAlertUnknown},
		"the hub had seen it and no longer knows": {res: assistantwire.NotifyResult{OK: true, Unknown: true},
			outcome: NeedsYouAlertSent, said: NeedsYouSaidUnknownAtHub, delivery: NeedsYouDeliveryUnknown, shown: NeedsYouAlertUnknown},
		"kept by the assistant for the hub": {res: assistantwire.NotifyResult{OK: true, Queued: true}, missed: "hub_away",
			outcome: NeedsYouAlertHeld, said: "hub_away", delivery: NeedsYouDeliveryQueued, shown: NeedsYouAlertQueued},
		"kept by the hub for a device that is offline": {res: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Kept: 1}, missed: "kept",
			outcome: NeedsYouAlertHeld, said: "kept", delivery: NeedsYouDeliveryQueued, shown: NeedsYouAlertQueued},
		"held back by push grading": {res: assistantwire.NotifyResult{OK: true, Held: true, Reason: "ln_p1", Devices: alertDevices(0)}, missed: "held",
			outcome: NeedsYouAlertHeld, said: "ln_p1", delivery: NeedsYouDeliveryHeld, shown: NeedsYouAlertHeld, recHeld: true},
		"dropped by a mute": {res: assistantwire.NotifyResult{OK: true, Reason: "muted", Devices: alertDevices(0)}, missed: "muted",
			outcome: NeedsYouAlertHeld, said: "muted", delivery: NeedsYouDeliveryNotSent, shown: NeedsYouAlertNotSent},
		"no device takes it": {res: assistantwire.NotifyResult{OK: true, Reason: "no_device", Devices: alertDevices(0)}, missed: "no_device",
			outcome: NeedsYouAlertHeld, said: "no_device", delivery: NeedsYouDeliveryNotSent, shown: NeedsYouAlertNotSent},
		"the request was refused": {err: refusal, refused: true,
			outcome: NeedsYouAlertFailed, said: NeedsYouSaidRefused, delivery: NeedsYouDeliveryNotSent, shown: NeedsYouAlertFailed, recFailed: true},
		"the request was never answered": {err: dropped,
			outcome: NeedsYouAlertFailed, said: NeedsYouSaidUnanswered, delivery: NeedsYouDeliveryUnknown, shown: NeedsYouAlertUnknown, recFailed: true},
	} {
		outcome, said, delivery, rec := NeedsYouAlertPushed(n, "item-1", "inbox_needs_you", c.err, c.refused, c.res, c.missed)
		if outcome != c.outcome || said != c.said || delivery != c.delivery {
			t.Errorf("%s: %s / %q / %s, want %s / %q / %s", name, outcome, said, delivery, c.outcome, c.said, c.delivery)
		}
		if shown := needsYouAlertPushShown(outcome, said, delivery); shown != c.shown {
			t.Errorf("%s: written down as %s, want %s", name, shown, c.shown)
		}
		// The record is found from the chain entry by its id and from the item by the item's, and says the same.
		if string(rec.ID) != n.ID || rec.InboxItemID != "item-1" || rec.Source != "inbox_needs_you" {
			t.Errorf("%s: record %+v, want the push's id and the item's", name, rec)
		}
		wantReason, wantDelivery := c.said, ""
		if c.recFailed {
			wantReason, wantDelivery = "", c.err.Error()
		}
		if rec.Held != c.recHeld || rec.HeldReason != wantReason || rec.DeliveryFailed != c.recFailed || rec.DeliveryReason != wantDelivery {
			t.Errorf("%s: record %+v, want held %v (%q) failed %v (%q)", name, rec, c.recHeld, wantReason, c.recFailed, wantDelivery)
		}
		// Only a push the hub handed to a device is recorded without a word on where it went.
		if plain := !rec.Held && rec.HeldReason == "" && !rec.DeliveryFailed; plain != (c.shown == NeedsYouAlertSent) {
			t.Errorf("%s: record %+v reads as delivered: %v, written down as %s", name, rec, plain, c.shown)
		}
	}
}

// An inbox that says nothing of where a push went is written down by the request's outcome, as it was before.
func TestNeedsYouAlertPushShownWithoutADeliveryWord(t *testing.T) {
	for _, outcome := range []string{NeedsYouAlertSent, NeedsYouAlertHeld, NeedsYouAlertFailed, NeedsYouAlertSkipped} {
		if shown := needsYouAlertPushShown(outcome, "anything", ""); shown != outcome {
			t.Errorf("%s is written down as %s", outcome, shown)
		}
	}
}

// Why no push was asked for: no hub, a notifications log that cannot be read, the alert's record already in the
// log, or a claim taken before with no saved record. A log that cannot be read is not a duplicate, asks for nothing
// and names no record; only a saved record is called saved, whether it makes the alert a duplicate or this push
// wrote it, and a push whose record no store took is still a push that went, with its record unconfirmed.
func TestNeedsYouAlertPushThatWasNotAskedFor(t *testing.T) {
	n := assistantwire.Notification{ID: "inbox-needs-you-item-1-abc"}
	for name, c := range map[string]struct {
		hub                             bool
		claimed, recorded, unsaved      bool
		err                             error
		outcome, said, delivery, record string
		duplicate, wantPushed           bool
	}{
		"no hub":                    {outcome: NeedsYouAlertFailed, said: NeedsYouSaidNoHub, delivery: NeedsYouDeliveryNotSent},
		"the log cannot be read":    {hub: true, err: errors.New("no database"), outcome: NeedsYouAlertFailed, said: NeedsYouSaidLogUnread, delivery: NeedsYouDeliveryNotSent},
		"the log holds the record":  {hub: true, recorded: true, outcome: NeedsYouAlertSkipped, duplicate: true, record: needsYouRecordSaved},
		"claimed before, no record": {hub: true, outcome: NeedsYouAlertSkipped, said: NeedsYouSaidClaimedBefore, duplicate: true, record: needsYouRecordUnconfirmed},
		"claimed now: the push goes": {hub: true, claimed: true, outcome: NeedsYouAlertSent, delivery: NeedsYouDeliverySent,
			record: needsYouRecordSaved, wantPushed: true},
		"claimed now: the push goes, its record is not saved": {hub: true, claimed: true, unsaved: true, outcome: NeedsYouAlertSent,
			delivery: NeedsYouDeliverySent, record: needsYouRecordUnconfirmed, wantPushed: true},
	} {
		pushed := false
		h := NeedsYouAlertHost[string]{}.Hub(c.hub,
			func(string) (bool, bool, error) { return c.claimed, c.recorded, c.err },
			func(string, assistantwire.Notification) (string, string, string, bool) {
				pushed = true
				return NeedsYouAlertSent, "", NeedsYouDeliverySent, !c.unsaved
			})
		outcome, duplicate, said, delivery, record := askNeedsYouAlertPush(h, "item-1", n)
		if outcome != c.outcome || duplicate != c.duplicate || said != c.said || delivery != c.delivery || record != c.record || pushed != c.wantPushed {
			t.Errorf("%s: %s dup=%v %q %q record=%q pushed=%v, want %s dup=%v %q %q record=%q pushed=%v", name,
				outcome, duplicate, said, delivery, record, pushed, c.outcome, c.duplicate, c.said, c.delivery, c.record, c.wantPushed)
		}
	}
}

// The same holds for a group mention decided message by message: what is written down says what is known, the
// mention keeps its verdict, and its push is not asked for again.
func TestNeedsYouMentionPushIsWrittenDownAsWhatIsKnown(t *testing.T) {
	id := NeedsYouAlertID("g", "m1")
	for name, c := range map[string]struct {
		prepare               func(b *alertBook)
		outcome, reason, said string
		verdict               string
		noRecord              bool
		pushes                int
	}{
		"a device took it": {prepare: func(b *alertBook) { b.delivery = NeedsYouDeliverySent },
			outcome: NeedsYouAlertSent, reason: NeedsYouAlertMention, verdict: NeedsYouDeliverySent, pushes: 1},
		"kept for the hub that is away": {prepare: func(b *alertBook) { b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued },
			outcome: NeedsYouAlertQueued, reason: NeedsYouAlertMention, said: "hub_away", verdict: NeedsYouDeliveryQueued, pushes: 1},
		"the hub no longer knows what became of it": {prepare: func(b *alertBook) { b.delivery, b.said = NeedsYouDeliveryUnknown, NeedsYouSaidUnknownAtHub },
			outcome: NeedsYouAlertUnknown, reason: NeedsYouAlertMention, said: NeedsYouSaidUnknownAtHub, verdict: NeedsYouDeliveryUnknown, pushes: 1},
		"no device takes it": {prepare: func(b *alertBook) { b.held, b.delivery = "no_device", NeedsYouDeliveryNotSent },
			outcome: NeedsYouAlertNotSent, reason: NeedsYouAlertMention, said: "no_device", verdict: NeedsYouDeliveryNotSent, pushes: 1},
		"the request was never answered": {prepare: alertUnanswered,
			outcome: NeedsYouAlertUnknown, reason: NeedsYouAlertMention, said: NeedsYouSaidUnanswered, verdict: NeedsYouDeliveryUnknown},
		"the log cannot be read": {prepare: func(b *alertBook) { b.logUnread = true },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertMention, said: NeedsYouSaidLogUnread, verdict: NeedsYouDeliveryNotSent, noRecord: true},
		"duplicate: the log holds the alert's record": {prepare: func(b *alertBook) { b.claimed[id] = true },
			outcome: NeedsYouAlertSkipped, reason: NeedsYouAlertDuplicate, verdict: NeedsYouAlertDuplicate},
		"duplicate: claimed before, its record not written yet": {prepare: func(b *alertBook) { b.claimedBefore = true },
			outcome: NeedsYouAlertSkipped, reason: NeedsYouAlertDuplicate, said: NeedsYouSaidClaimedBefore, verdict: NeedsYouAlertDuplicate, noRecord: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
			c.prepare(b)
			b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
			b.wantDecision("g", "100", c.outcome, c.reason, c.pushes)
			b.wantVerdicts("g", map[string]string{"m1": c.verdict})
			wantDetail := alertWhy(c.reason)
			if c.said != "" {
				wantDetail += " · " + c.said
			}
			if !c.noRecord {
				wantDetail += " · " + id
			}
			if c.said == NeedsYouSaidClaimedBefore { // a record may exist and is not known to be saved
				wantDetail += " · " + alertRecordUnconfirmed
			}
			entries := b.entries("g")
			if len(entries) != 1 || entries[0].detail != wantDetail {
				t.Fatalf("chain entries %+v, want one with detail %q", entries, wantDetail)
			}
			if wantText, _ := NeedsYouAlertChainCopy(i18n.En, c.outcome, c.reason, "", ""); entries[0].text != wantText {
				t.Errorf("chain text %q, want %q", entries[0].text, wantText)
			}

			// Whatever became of it, the mention is decided: a message that follows asks for nothing.
			b.held, b.delivery, b.said, b.logUnread, b.claimedBefore = "", "", "", false, false
			b.next("g", "101")
			b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, c.pushes)
		})
	}
}

// A hub's answer that names no device count says nothing of where the push went. Decided message by message, such
// an alert starts no quiet time: a message that follows asks for nothing again, and a new colleague's mention within
// ten minutes is decided on its own. Only an answer that names at least one device starts the quiet time, as it
// did, and an answer that names none, a queued push and a held one start none, as before. The count is the hub's
// device routes: it does not say that the owner saw the alert.
func TestNeedsYouMentionAnAnswerThatNamesNoDevicesStartsNoQuietTime(t *testing.T) {
	for name, c := range map[string]struct {
		answer            assistantwire.NotifyResult
		missed            string
		outcome, verdict  string
		quiet             bool // the alert starts the quiet time: the second mention stays quiet
		secondMentionSaid string
	}{
		"the hub names no device count": {answer: assistantwire.NotifyResult{OK: true},
			outcome: NeedsYouAlertUnknown, verdict: NeedsYouDeliveryUnknown},
		"the hub handed it to a device": {answer: assistantwire.NotifyResult{OK: true, Devices: alertDevices(1)},
			outcome: NeedsYouAlertSent, verdict: NeedsYouDeliverySent, quiet: true},
		"the hub names no device at all": {answer: assistantwire.NotifyResult{OK: true, Devices: alertDevices(0), Reason: "no_device"}, missed: "no_device",
			outcome: NeedsYouAlertNotSent, verdict: NeedsYouDeliveryNotSent},
		"kept for the hub that is away": {answer: assistantwire.NotifyResult{OK: true, Queued: true}, missed: "hub_away",
			outcome: NeedsYouAlertQueued, verdict: NeedsYouDeliveryQueued},
		"held back by push grading": {answer: assistantwire.NotifyResult{OK: true, Held: true, Reason: "ln_p1", Devices: alertDevices(0)}, missed: "held",
			outcome: NeedsYouAlertHeld, verdict: NeedsYouDeliveryHeld},
	} {
		t.Run(name, func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
			b.answer, b.missed = &c.answer, c.missed
			b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
			b.wantDecision("g", "100", c.outcome, NeedsYouAlertMention, 1)
			b.wantVerdicts("g", map[string]string{"m1": c.verdict})
			if at := b.decided("g", "100").AlertedAt(); at.IsZero() == c.quiet {
				t.Fatalf("the item counts as alerted at %v, want a quiet time started: %v", at, c.quiet)
			}

			// Somebody answers the mention: nothing is asked for again, whatever became of the first push.
			b.answer, b.missed = &assistantwire.NotifyResult{OK: true, Devices: alertDevices(1)}, "" // from here on a device takes it
			b.next("g", "101")
			b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)

			// A second colleague mentions the owner moments later.
			b.mentioned("g", "102", mentionBy("m2", needsYouSenderColleague))
			if c.quiet {
				b.wantDecision("g", "102", NeedsYouAlertSkipped, NeedsYouAlertRecent, 1)
				return
			}
			b.wantDecision("g", "102", NeedsYouAlertSent, NeedsYouAlertMention, 2)
			b.wantVerdicts("g", map[string]string{"m1": c.verdict, "m2": NeedsYouDeliverySent})
			if b.pushedFor("g", "m1") != 1 || b.pushedFor("g", "m2") != 1 {
				t.Errorf("pushes %+v, want one for each mention: the first is not asked for again", b.pushes)
			}
		})
	}

	// The item-level rule is as it was: an answer that names no device count still keeps the next message quiet.
	t.Run("the item-level rule keeps its quiet time", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOff)
		b.answer = &assistantwire.NotifyResult{OK: true}
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertUnknown, NeedsYouAlertMention, 1)
		if at := b.decided("g", "100").AlertedAt(); at.IsZero() {
			t.Fatal("the item does not count as alerted: the item-level rule goes by the request's outcome")
		}
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague))
		b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertRecent, 1)
	})
}

// The words a decision is shown with, in each language: a queued push does not promise that it arrives, a
// duplicate says only that the request was a repeat and was not sent again (it does not say that the owner was
// alerted), and each of the new outcomes has words of its own.
func TestNeedsYouAlertPushCopy(t *testing.T) {
	id := NeedsYouAlertID("item-1", "100")
	text, detail := NeedsYouAlertChainCopy(i18n.En, NeedsYouAlertSkipped, NeedsYouAlertDuplicate, "", id)
	if text != "No alert" || detail != "Repeat of an alert already asked for, not sent again · "+id {
		t.Errorf("a duplicate whose record the log holds reads %q / %q", text, detail)
	}
	if _, detail = NeedsYouAlertChainCopy(i18n.En, NeedsYouAlertSkipped, NeedsYouAlertDuplicate, NeedsYouSaidClaimedBefore, ""); detail != "Repeat of an alert already asked for, not sent again · claimed_before" {
		t.Errorf("a duplicate without a record reads %q", detail)
	}
	if text, detail = NeedsYouAlertChainCopy(i18n.En, NeedsYouAlertQueued, NeedsYouAlertDM, "hub_away", id); text != "Alert queued, delivery not confirmed yet" || !strings.HasSuffix(detail, " · hub_away · "+id) {
		t.Errorf("a queued push reads %q / %q", text, detail)
	}
	if text, detail = NeedsYouAlertChainCopy(i18n.En, NeedsYouAlertFailed, NeedsYouAlertDM, NeedsYouSaidLogUnread, ""); text != "Alert could not be sent" || !strings.HasSuffix(detail, " · log_unread") {
		t.Errorf("a log that cannot be read reads %q / %q", text, detail)
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		seen := map[string]string{}
		for _, outcome := range []string{NeedsYouAlertSent, NeedsYouAlertHeld, NeedsYouAlertFailed, NeedsYouAlertUnknown, NeedsYouAlertQueued,
			NeedsYouAlertNotSent, NeedsYouAlertSkipped} {
			text, _ := NeedsYouAlertChainCopy(l, outcome, NeedsYouAlertDM, "", "")
			if text == "" || strings.Contains(text, "assistant-inbox_chain") || seen[text] != "" {
				t.Errorf("%v: %s reads %q, want words of its own (also used by %q)", l, outcome, text, seen[text])
			}
			seen[text] = outcome
		}
		if why := needsYouAlertWhy(l, NeedsYouAlertDuplicate); why == "" || why == needsYouAlertWhy(l, "") {
			t.Errorf("%v: a duplicate reads %q, want words of its own", l, why)
		}
	}
	// The two that used to promise more than is known.
	for l, banned := range map[i18n.Lang][]string{i18n.ZhHans: {"稍后送达", "已提醒过"}, i18n.Ja: {"後で配信", "通知済み"}} { // i18n-ignore
		queued, _ := NeedsYouAlertChainCopy(l, NeedsYouAlertQueued, NeedsYouAlertDM, "", "")
		for _, word := range banned {
			if strings.Contains(queued+needsYouAlertWhy(l, NeedsYouAlertDuplicate), word) {
				t.Errorf("%v: %q is still said of a queued push or a duplicate", l, word)
			}
		}
	}
}
