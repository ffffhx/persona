package inboxcontext

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The message-by-message rule for group mentions (needs_you_alert_mentions.go). Every input here is made up: no
// connector reports which messages mention the owner yet, so the tests put the mentions on the fake inbox's item
// themselves, the way a connector's report would. What an item without such a report gets is tested too.

// mentionBy is an unanswered message that mentions the owner, written by a sender of class.
func mentionBy(id, class string) needsYouMention {
	return needsYouMention{id: id, sender: "user-" + id, class: class}
}

// mentionGroup is a group item of the chat connector that is a mention, with the messages that mention the owner
// as a connector would report them.
func mentionGroup(mentions ...needsYouMention) *alertItem {
	return alertChat("g", "larkx", "mention", func(it *alertItem) { it.mentions, it.mentionsKnown = mentions, true })
}

// reported is what the item's connector reported of its mentions, nil when it reported nothing.
func (it *alertItem) reported() *needsYouMentions {
	if !it.mentionsKnown {
		return nil
	}
	return &needsYouMentions{list: it.mentions}
}

// mentionBook is a fake inbox with the item-level alert in mode and the message-by-message rule in byMessage.
func mentionBook(t *testing.T, mode, byMessage string) *alertBook {
	b := newAlertBook(t, mode, "")
	b.byMessage = byMessage
	return b
}

// mentioned brings a new newest message that mentions the owner into the item and runs the pass.
func (b *alertBook) mentioned(id, last string, m needsYouMention) {
	it := b.items[id]
	it.mentions = append(it.mentions, m)
	b.next(id, last)
}

// verdicts are the mentions the item's marker keeps as decided, by message id.
func (b *alertBook) verdicts(id string) map[string]string {
	out := map[string]string{}
	if m := b.items[id].mark; m != nil {
		for _, j := range m.state.Mentions {
			out[j.ID] = j.Verdict
		}
	}
	return out
}

// age moves what the item's marker keeps of its alerts back in time by d, as if d had passed since.
func (b *alertBook) age(id string, d time.Duration) {
	m := b.items[id].mark
	for i := range m.state.Mentions {
		m.state.Mentions[i].At = m.state.Mentions[i].At.Add(-d)
	}
	if !m.state.AlertedAt.IsZero() {
		m.state.AlertedAt = m.state.AlertedAt.Add(-d)
	}
}

// pushedFor counts the pushes asked for the alert named by the message of.
func (b *alertBook) pushedFor(id, of string) int {
	n := 0
	for _, p := range b.pushes {
		if p.ID == NeedsYouAlertID(id, of) {
			n++
		}
	}
	return n
}

func (b *alertBook) wantVerdicts(id string, want map[string]string) {
	b.t.Helper()
	got := b.verdicts(id)
	if len(got) != len(want) {
		b.t.Errorf("%s: decided mentions %v, want %v", id, got, want)
		return
	}
	for m, v := range want {
		if got[m] != v {
			b.t.Errorf("%s: mention %s is kept as %q, want %q (all: %v)", id, m, got[m], v, got)
		}
	}
}

func (b *alertBook) wantDecision(id, of, outcome, reason string, pushes int) {
	b.t.Helper()
	if mark := b.decided(id, of); mark.Outcome() != outcome || mark.Reason() != reason {
		b.t.Errorf("%s: the messages up to %s decided %s/%s, want %s/%s", id, of, mark.Outcome(), mark.Reason(), outcome, reason)
	}
	if len(b.pushes) != pushes {
		b.t.Errorf("%s: %d pushes were asked for after the messages up to %s, want %d", id, len(b.pushes), of, pushes)
	}
}

// A message that follows a mention without mentioning the owner finds nothing new: it never brings the mention
// back, within the quiet time or after it, whatever became of the mention's push. The item-level rule rings again
// for such a message once the quiet time is over, or at once when the push before reached no device.
func TestNeedsYouMentionAFollowingMessageDoesNotBringTheMentionBack(t *testing.T) {
	for _, first := range []struct {
		name            string
		held, delivery  string
		fail            int
		outcome, kept   string
		pushesTheHubGot int
	}{
		{name: "delivered", outcome: NeedsYouAlertSent, kept: NeedsYouDeliverySent, pushesTheHubGot: 1},
		{name: "refused", fail: 1, delivery: NeedsYouDeliveryNotSent, outcome: NeedsYouAlertFailed, kept: NeedsYouDeliveryNotSent},
		{name: "no answer", fail: 1, delivery: NeedsYouDeliveryUnknown, outcome: NeedsYouAlertUnknown, kept: NeedsYouDeliveryUnknown},
		{name: "held by push grading", held: "grading", delivery: NeedsYouDeliveryHeld, outcome: NeedsYouAlertHeld, kept: NeedsYouDeliveryHeld, pushesTheHubGot: 1},
		{name: "queued while the hub is away", held: "hub_away", delivery: NeedsYouDeliveryQueued, outcome: NeedsYouAlertQueued, kept: NeedsYouDeliveryQueued, pushesTheHubGot: 1},
		{name: "outcome not known", delivery: NeedsYouDeliveryUnknown, outcome: NeedsYouAlertUnknown, kept: NeedsYouDeliveryUnknown, pushesTheHubGot: 1},
	} {
		t.Run(first.name, func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
			b.held, b.delivery, b.failNext = first.held, first.delivery, first.fail
			b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
			b.wantDecision("g", "100", first.outcome, NeedsYouAlertMention, first.pushesTheHubGot)
			b.wantVerdicts("g", map[string]string{"m1": first.kept})

			b.held, b.delivery = "", "" // from here on the hub would deliver
			b.next("g", "101")          // somebody answers the mention, within the quiet time
			b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, first.pushesTheHubGot)

			b.age("g", NeedsYouAlertCooldown+time.Minute)
			b.next("g", "102") // and again after it
			b.wantDecision("g", "102", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, first.pushesTheHubGot)
			b.wantVerdicts("g", map[string]string{"m1": first.kept})
			if len(b.claimed) != 1 {
				t.Errorf("claims %v, want the first mention's alone: its push is never asked for again", b.claimed)
			}
		})
	}

	t.Run("the item-level rule rings again after the quiet time", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOff)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.age("g", NeedsYouAlertCooldown+time.Minute)
		b.next("g", "101")
		b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 2)
		b.wantVerdicts("g", map[string]string{}) // off: no mention is kept
	})
}

// A new colleague's mention is decided on its own while the alert before is still queued or its outcome is not
// known: the quiet time runs only from an alert known to have reached a device. The earlier push is not asked for
// again, and the new one has its own id.
func TestNeedsYouMentionANewMentionIsDecidedOnItsOwnWhileTheFirstIsQueuedOrNotKnown(t *testing.T) {
	for _, first := range []struct{ name, held, delivery, outcome string }{
		{"queued while the hub is away", "hub_away", NeedsYouDeliveryQueued, NeedsYouAlertQueued},
		{"kept for an offline device", "no_device", NeedsYouDeliveryQueued, NeedsYouAlertQueued},
		{"outcome not known", "", NeedsYouDeliveryUnknown, NeedsYouAlertUnknown},
	} {
		t.Run(first.name, func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
			b.held, b.delivery = first.held, first.delivery
			b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
			b.wantDecision("g", "100", first.outcome, NeedsYouAlertMention, 1)
			if at := b.decided("g", "100").AlertedAt(); !at.IsZero() {
				t.Fatalf("the item counts as alerted at %v, want not: no device is known to have taken the push", at)
			}

			b.held, b.delivery = "", ""
			b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague)) // moments later
			b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 2)
			b.wantVerdicts("g", map[string]string{"m1": first.delivery, "m2": NeedsYouDeliverySent})
			if b.pushedFor("g", "m1") != 1 || b.pushedFor("g", "m2") != 1 {
				t.Errorf("pushes %+v, want one for each mention: the first is not asked for again", b.pushes)
			}
		})
	}
}

// After an alert that reached a device and that the owner has not dealt with, a second colleague's mention within
// the quiet time stays quiet and is never made up for: not when the quiet time ends, and not by a message that
// follows. A new colleague's mention after the quiet time is decided again, and so is one after the owner dealt
// with the item.
func TestNeedsYouMentionWithinTheQuietTimeOfADeliveredAlertIsNotMadeUpLater(t *testing.T) {
	delivered := func(t *testing.T) *alertBook {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
		return b
	}

	t.Run("not made up when the quiet time ends", func(t *testing.T) {
		b := delivered(t)
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague))
		b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertRecent, 1)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouDeliverySent, "m2": NeedsYouAlertRecent})

		b.age("g", NeedsYouAlertCooldown+time.Minute)
		b.pass() // nothing new came in: a pass on its own decides nothing
		b.next("g", "102")
		b.wantDecision("g", "102", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)
		if b.pushedFor("g", "m2") != 0 {
			t.Errorf("pushes %+v: the mention kept quiet by the quiet time rang later", b.pushes)
		}

		b.mentioned("g", "103", mentionBy("m3", needsYouSenderColleague))
		b.wantDecision("g", "103", NeedsYouAlertSent, NeedsYouAlertMention, 2)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouDeliverySent, "m2": NeedsYouAlertRecent, "m3": NeedsYouDeliverySent})
		if b.pushedFor("g", "m3") != 1 {
			t.Errorf("pushes %+v, want the new alert named by the third mention", b.pushes)
		}
	})

	t.Run("exactly at the end of the quiet time a new mention alerts", func(t *testing.T) {
		b := delivered(t)
		b.age("g", NeedsYouAlertCooldown)
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague))
		b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 2)
	})

	t.Run("once the owner read the item a new mention alerts at once", func(t *testing.T) {
		b := delivered(t)
		b.items["g"].read = true
		b.pass()
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague)) // unread again
		b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 2)
	})

	t.Run("two mentions that arrive together ring once, named by the newer", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague), mentionBy("m2", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouDeliverySent, "m2": NeedsYouDeliverySent})
		if b.pushedFor("g", "m2") != 1 {
			t.Errorf("pushes %+v, want one named by the newer mention", b.pushes)
		}
	})
}

// Only a sender the connector confirmed as a colleague counts. A mention by an outside contact, a bot or a sender
// whose kind the connector did not confirm stays quiet with its reason, and so does a group mention the connector
// reported no messages for (an older connector). With the rule off, or only recording beside the item-level rule,
// the item-level rule decides as it always did.
func TestNeedsYouMentionOnlyAConfirmedColleagueCounts(t *testing.T) {
	cases := []struct {
		name   string
		item   func() *alertItem
		reason string
	}{
		{"an outside contact", func() *alertItem { return mentionGroup(mentionBy("m1", needsYouSenderExternal)) }, NeedsYouAlertMentionerExternal},
		{"a bot", func() *alertItem { return mentionGroup(mentionBy("m1", needsYouSenderBot)) }, NeedsYouAlertMentionerBot},
		{"a sender not confirmed", func() *alertItem { return mentionGroup(mentionBy("m1", "")) }, NeedsYouAlertMentionerUnknown},
		{"a kind this version does not know", func() *alertItem { return mentionGroup(mentionBy("m1", "contractor")) }, NeedsYouAlertMentionerUnknown},
		{"no message mentions the owner by name", func() *alertItem { return mentionGroup() }, NeedsYouAlertNoOpenMention},
		{"a connector that reports no messages", func() *alertItem { return alertChat("g", "larkx", "mention", nil) }, NeedsYouAlertNoMessages},
	}
	for _, c := range cases {
		t.Run(c.name+", deciding", func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
			b.put(c.item())
			b.wantDecision("g", "100", NeedsYouAlertSkipped, c.reason, 0)
			b.wantVerdicts("g", map[string]string{})
			if entries := b.entries("g"); len(entries) != 1 || entries[0].detail != alertWhy(c.reason) || alertWhy(c.reason) == alertWhy("") {
				t.Errorf("entries %+v, want one that says why in its own words", entries)
			}
		})
		t.Run(c.name+", recording beside the item-level rule", func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeRecord)
			b.put(c.item())
			b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1) // the item-level rule's decision stands
			b.wantVerdicts("g", map[string]string{})
		})
		t.Run(c.name+", off", func(t *testing.T) {
			b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOff)
			b.put(c.item())
			b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
		})
	}

	t.Run("an outside contact's mention after a colleague's stays quiet", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.age("g", NeedsYouAlertCooldown+time.Minute)
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderExternal))
		b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertMentionerExternal, 1)
	})

	t.Run("a colleague's mention after an outside contact's alerts for the colleague's", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderExternal)))
		b.wantDecision("g", "100", NeedsYouAlertSkipped, NeedsYouAlertMentionerExternal, 0)
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague))
		b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 1)
		b.wantVerdicts("g", map[string]string{"m2": NeedsYouDeliverySent})
	})
}

// The do-not-alert list is matched against whoever mentioned the owner and against the chat, never against whoever
// spoke last.
func TestNeedsYouMentionQuietListIsMatchedAgainstWhoMentioned(t *testing.T) {
	t.Run("a listed last speaker does not keep a colleague's mention quiet", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.quiet = "sender-g" // the newest message's sender, as the item's tag has it
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
	})
	t.Run("a listed colleague's mention stays quiet", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.quiet = "user-m1"
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertSkipped, NeedsYouAlertListed, 0)
	})
	t.Run("a listed chat keeps every mention in it quiet, and the mention is decided", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		b.quiet = "chat-g"
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertSkipped, NeedsYouAlertListed, 0)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouAlertListed})
	})
}

// What is only recorded and what is pushed are kept apart. With the item-level alert in record mode the rule's
// decisions are written down as recorded and nothing is pushed; recording beside the item-level rule leaves that
// rule's pushes as they are; and a recorded alert never keeps a pushed one quiet.
func TestNeedsYouMentionRecordedAndPushedAreKeptApart(t *testing.T) {
	t.Run("deciding with the alert in record mode pushes nothing", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeRecord, NeedsYouAlertModeOn)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertRecorded, NeedsYouAlertMention, 0)
		b.mentioned("g", "101", mentionBy("m2", needsYouSenderColleague))
		b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertRecent, 0)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouAlertRecorded, "m2": NeedsYouAlertRecent})
		if len(b.claimed) != 0 {
			t.Errorf("claims %v, want none: record mode asks the hub for nothing", b.claimed)
		}
	})

	t.Run("recording beside the item-level rule keeps that rule's pushes", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeRecord)
		b.put(mentionGroup(mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouAlertRecorded})
		if b.pushedFor("g", "100") != 1 {
			t.Errorf("pushes %+v, want the item-level rule's, named by the newest message", b.pushes)
		}
		b.age("g", NeedsYouAlertCooldown+time.Minute)
		b.next("g", "101") // the item-level rule rings for the message that follows; the record says this rule would not
		b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 2)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouAlertRecorded})
	})

	t.Run("a recorded alert does not keep a pushed one quiet", func(t *testing.T) {
		now := time.Now()
		judged := []needsYouMentionJudged{
			{ID: "m1", Verdict: NeedsYouDeliverySent, At: now.Add(-time.Hour)},
			{ID: "m2", Verdict: NeedsYouAlertRecorded, At: now.Add(-time.Minute)},
			{ID: "m3", Verdict: NeedsYouDeliveryQueued, At: now},
			{ID: "m4", Verdict: NeedsYouDeliveryUnknown, At: now},
			{ID: "m5", Verdict: NeedsYouAlertRecent, At: now},
		}
		if at := needsYouMentionsRang(judged, false); !at.Equal(now.Add(-time.Hour)) {
			t.Errorf("pushed: last rang at %v, want the delivered push's time alone", at)
		}
		if at := needsYouMentionsRang(judged, true); !at.Equal(now.Add(-time.Minute)) {
			t.Errorf("recorded: last rang at %v, want the recorded alert's time", at)
		}
		if at := needsYouMentionsRang(nil, true); !at.IsZero() {
			t.Errorf("no mention decided: last rang at %v, want never", at)
		}
	})
}

// What is known of where a push went, from the request's failure and the hub's answer.
func TestNeedsYouAlertPushDelivery(t *testing.T) {
	none, one := 0, 1
	for _, c := range []struct {
		name    string
		err     error
		refused bool
		res     assistantwire.NotifyResult
		want    string
	}{
		{"refused by the manager or the hub", errors.New("refused"), true, assistantwire.NotifyResult{}, NeedsYouDeliveryNotSent},
		{"no answer", errors.New("the link dropped"), false, assistantwire.NotifyResult{}, NeedsYouDeliveryUnknown},
		{"kept in the outbox", nil, false, assistantwire.NotifyResult{OK: true, Queued: true}, NeedsYouDeliveryQueued},
		{"seen before, outcome lost", nil, false, assistantwire.NotifyResult{OK: true, Unknown: true}, NeedsYouDeliveryUnknown},
		{"a device took it", nil, false, assistantwire.NotifyResult{OK: true, Devices: &one}, NeedsYouDeliverySent},
		{"a hub that reports no devices", nil, false, assistantwire.NotifyResult{OK: true}, NeedsYouDeliveryUnknown},
		{"held by push grading", nil, false, assistantwire.NotifyResult{OK: true, Held: true, Reason: "grading", Devices: &none}, NeedsYouDeliveryHeld},
		{"kept for an offline device", nil, false, assistantwire.NotifyResult{OK: true, Devices: &none, Kept: 1, Reason: "no_device"}, NeedsYouDeliveryQueued},
		{"no device", nil, false, assistantwire.NotifyResult{OK: true, Devices: &none, Reason: "no_device"}, NeedsYouDeliveryNotSent},
		{"muted", nil, false, assistantwire.NotifyResult{OK: true, Reason: "muted"}, NeedsYouDeliveryNotSent},
	} {
		// The outcome is the one the inbox makes of the same answer: sent only when nothing says a device missed it.
		missed := ""
		switch {
		case c.res.Queued:
			missed = "hub_away"
		case c.res.Held:
			missed = "held"
		case c.res.Reason != "":
			missed = c.res.Reason
		}
		outcome, _ := NeedsYouAlertPushOutcome(c.err, missed, c.res.Reason)
		if got := NeedsYouAlertPushDelivery(c.err, c.refused, c.res, outcome); got != c.want {
			t.Errorf("%s: delivery %q, want %q", c.name, got, c.want)
		}
	}
}

// A decided mention takes its verdict from its push; an inbox that does not say where the push went is read from
// the outcome, and a failure of unknown kind counts as one that may have rung.
func TestNeedsYouPushVerdict(t *testing.T) {
	for _, c := range []struct {
		outcome, delivery string
		duplicate         bool
		want              string
	}{
		{NeedsYouAlertSkipped, "", true, NeedsYouAlertDuplicate},
		{NeedsYouAlertSent, NeedsYouDeliveryUnknown, false, NeedsYouDeliveryUnknown},
		{NeedsYouAlertHeld, NeedsYouDeliveryQueued, false, NeedsYouDeliveryQueued},
		{NeedsYouAlertSent, "", false, NeedsYouDeliverySent},
		{NeedsYouAlertHeld, "", false, NeedsYouDeliveryHeld},
		{NeedsYouAlertFailed, "", false, NeedsYouDeliveryUnknown},
	} {
		if got := needsYouPushVerdict(c.outcome, c.delivery, c.duplicate); got != c.want {
			t.Errorf("%s/%q/duplicate %v: verdict %q, want %q", c.outcome, c.delivery, c.duplicate, got, c.want)
		}
	}
}

// The marker keeps the newest decided mentions, stores them with the marker and reads them back.
func TestNeedsYouMentionsAreKeptWithTheMarker(t *testing.T) {
	var mark NeedsYouAlertMark
	at := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	ids := make([]string, NeedsYouMentionsMax+3)
	for i := range ids {
		ids[i] = "m" + string(rune('A'+i%26)) + string(rune('a'+i/26))
	}
	mark.judgeMentions(ids, NeedsYouAlertPending, at)
	if kept := mark.state.Mentions; len(kept) != NeedsYouMentionsMax || kept[0].ID != ids[3] || kept[len(kept)-1].ID != ids[len(ids)-1] {
		t.Fatalf("kept %d mentions from %q to %q, want the newest %d", len(kept), kept[0].ID, kept[len(kept)-1].ID, NeedsYouMentionsMax)
	}
	mark.settleMentions(ids[len(ids)-1:], NeedsYouDeliverySent)
	mark.settleMentions(ids[len(ids)-1:], NeedsYouDeliveryUnknown) // settled already: the first word stands
	data, err := mark.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var back NeedsYouAlertMark
	if err := back.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	last := back.state.Mentions[len(back.state.Mentions)-1]
	if len(back.state.Mentions) != NeedsYouMentionsMax || last.ID != ids[len(ids)-1] || last.Verdict != NeedsYouDeliverySent || !last.At.Equal(at) {
		t.Errorf("read back %d mentions ending in %+v, want the settled newest one", len(back.state.Mentions), last)
	}
	if first := back.state.Mentions[0]; first.Verdict != NeedsYouAlertPending {
		t.Errorf("the oldest kept mention reads %+v, want still pending", first)
	}
}

// Every reason and the unknown outcome have their own words in each of the three languages.
func TestNeedsYouMentionCopy(t *testing.T) {
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		fallback := needsYouAlertWhy(l, "")
		seen := map[string]string{}
		for _, reason := range []string{NeedsYouAlertNoMessages, NeedsYouAlertNoOpenMention, NeedsYouAlertMentionerExternal,
			NeedsYouAlertMentionerBot, NeedsYouAlertMentionerUnknown, NeedsYouAlertMentionJudged} {
			why := needsYouAlertWhy(l, reason)
			if why == "" || why == fallback || seen[why] != "" {
				t.Errorf("%v: %s reads %q, want words of its own (also used by %q)", l, reason, why, seen[why])
			}
			seen[why] = reason
		}
		text, _ := NeedsYouAlertChainCopy(l, NeedsYouAlertUnknown, NeedsYouAlertMention, "", "")
		if skipped, _ := NeedsYouAlertChainCopy(l, NeedsYouAlertSkipped, NeedsYouAlertMention, "", ""); text == "" || text == skipped {
			t.Errorf("%v: the unknown outcome reads %q, want words of its own", l, text)
		}
	}
}
