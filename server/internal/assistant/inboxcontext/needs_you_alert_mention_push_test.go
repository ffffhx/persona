package inboxcontext

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// These tests are about what a push says when a group mention is decided message by message. As in
// needs_you_alert_mentions_test.go the mentions are written by the tests, the way a connector's report would: no
// connector reports them yet, and a report carries a message's id, its sender's id and the kind of sender, no name
// and no text. The item's own sender, preview and summary are its newest message's.

// mentionSaid is what such a push says in place of a message's author and text.
var mentionSaid = i18n.T(i18n.En, "assistant-inbox_chain.alert_why_mention")

// answeredBy makes the item's newest message somebody else's ordinary reply, as the item holds it.
func answeredBy(it *alertItem) {
	it.sender, it.preview, it.summary = "Second Speaker", "an unrelated reply", "Second Speaker asks about lunch"
}

// wantNeutralPush checks that the push names the group by want and says only that the owner was mentioned: nothing
// of the item's newest message, and no id in place of a name.
func wantNeutralPush(t *testing.T, n assistantwire.Notification, id, wantTitle string) {
	t.Helper()
	if n.ID != id || n.RelatedKey != id || n.Title != wantTitle || n.Body != mentionSaid {
		t.Fatalf("push %+v, want %s titled %q saying %q", n, id, wantTitle, mentionSaid)
	}
	for _, leaked := range []string{"Second Speaker", "unrelated reply", "lunch", "user-m", "sender-g"} {
		if strings.Contains(n.Title+"\n"+n.Body, leaked) {
			t.Fatalf("push %+v carries %q: the newest message's author or text, or an id, in an alert for a mention", n, leaked)
		}
	}
}

// One colleague mentions the owner and somebody else speaks next, both in the same round: the alert is for the
// mention, and neither the push nor its record carries the second speaker's name or words. A message that follows
// asks for nothing again.
func TestNeedsYouMentionPushSaysNothingOfWhoSpokeNext(t *testing.T) {
	b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
	b.delivery = NeedsYouDeliverySent
	it := mentionGroup(mentionBy("m1", needsYouSenderColleague))
	answeredBy(it)
	b.put(it)
	b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
	id := NeedsYouAlertID("g", "m1")
	wantNeutralPush(t, b.pushes[0], id, "Needs you: Example chat")

	// The record of the push says what the push said.
	_, _, _, rec := NeedsYouAlertPushed(b.pushes[0], "g", "inbox_needs_you", nil, false, assistantwire.NotifyResult{OK: true, Devices: alertDevices(1)}, "")
	if string(rec.ID) != id || rec.Title != b.pushes[0].Title || rec.Body != mentionSaid || string(rec.InboxItemID) != "g" {
		t.Fatalf("record %+v, want the push's title and words under %s for item g", rec, id)
	}

	// An ordinary message after it: decided before, no second push.
	b.items["g"].sender, b.items["g"].preview = "Third Speaker", "another reply"
	b.next("g", "101")
	b.wantDecision("g", "101", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)
	if entries := b.entries("g"); len(entries) != 2 || strings.Contains(entries[0].detail+entries[1].detail, "Speaker") {
		t.Fatalf("chain entries %+v, want the alert and the quiet decision, neither naming a speaker", entries)
	}
}

// Several mentions in one round ring once, under the newest mention's id, and say the same neutral words: the push
// does not pick one of the authors. A new colleague's mention after the quiet time rings again, the same way.
func TestNeedsYouMentionPushForSeveralMentions(t *testing.T) {
	b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
	b.delivery = NeedsYouDeliverySent
	it := mentionGroup(mentionBy("m1", needsYouSenderColleague), mentionBy("m2", needsYouSenderColleague))
	answeredBy(it)
	b.put(it)
	b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
	b.wantVerdicts("g", map[string]string{"m1": NeedsYouDeliverySent, "m2": NeedsYouDeliverySent})
	wantNeutralPush(t, b.pushes[0], NeedsYouAlertID("g", "m2"), "Needs you: Example chat")

	b.age("g", NeedsYouAlertCooldown+time.Minute)
	b.mentioned("g", "101", mentionBy("m3", needsYouSenderColleague))
	b.wantDecision("g", "101", NeedsYouAlertSent, NeedsYouAlertMention, 2)
	wantNeutralPush(t, b.pushes[1], NeedsYouAlertID("g", "m3"), "Needs you: Example chat")
	if b.pushedFor("g", "m1") != 0 || b.pushedFor("g", "m2") != 1 || b.pushedFor("g", "m3") != 1 {
		t.Fatalf("pushes %+v, want one for the first round's newest mention and one for the new mention", b.pushes)
	}
}

// A group without a title is named by its source, and one without either by the neutral words alone: never by the
// newest message's sender, which is what an item-level push falls back to.
func TestNeedsYouMentionPushWithoutATitle(t *testing.T) {
	b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
	b.delivery = NeedsYouDeliverySent
	it := mentionGroup(mentionBy("m1", needsYouSenderColleague))
	answeredBy(it)
	it.title = ""
	b.put(it)
	b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
	wantNeutralPush(t, b.pushes[0], NeedsYouAlertID("g", "m1"), "Needs you: source larkx")

	for name, c := range map[string]struct{ title, source, want string }{
		"a title":                {"Example chat", "Chat source", "Needs you: Example chat"},
		"a title of blanks":      {" \n ", "Chat source", "Needs you: Chat source"},
		"no title":               {"", "Chat source", "Needs you: Chat source"},
		"no title and no source": {"", "", "Needs you: " + mentionSaid},
	} {
		n := NeedsYouMentionNotification(i18n.En, "item-1", c.title, c.source, "n1")
		if n.Title != c.want || n.Body != mentionSaid || n.Subtitle != c.source || n.Link != "/inbox/item-1" || n.GateClass != assistantwire.PushGateDecision {
			t.Errorf("%s: %+v, want title %q, the neutral words, the source and the item's link", name, n, c.want)
		}
	}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		if n := NeedsYouMentionNotification(l, "item-1", "Example chat", "Chat source", "n1"); n.Body != i18n.T(l, "assistant-inbox_chain.alert_why_mention") || n.Body == mentionSaid {
			t.Errorf("%s: body %q, want the words in the owner's language", l, n.Body)
		}
	}
}

// What did not change: a group mention the item-level rule decides, with the message-by-message rule off or only
// recording, and a direct chat, still say who wrote the newest message and what it says.
func TestNeedsYouAlertPushKeepsTheNewestMessageOutsideTheMessageByMessageRule(t *testing.T) {
	for name, byMessage := range map[string]string{"off": NeedsYouAlertModeOff, "record": NeedsYouAlertModeRecord} {
		b := mentionBook(t, NeedsYouAlertModeOn, byMessage)
		it := mentionGroup(mentionBy("m1", needsYouSenderColleague))
		answeredBy(it)
		b.put(it, alertChat("dm", "larkx", "dm", nil))
		if len(b.pushes) != 2 {
			t.Fatalf("%s: pushes %+v, want the mention's and the direct chat's", name, b.pushes)
		}
		for _, n := range b.pushes {
			want := "Example Sender: hello"
			if n.ID == NeedsYouAlertID("g", "100") {
				want = "Second Speaker: an unrelated reply"
			}
			if n.Title != "Needs you: Example chat" || n.Body != want {
				t.Errorf("%s: push %+v, want the newest message's author and words (%q)", name, n, want)
			}
		}
	}
}
