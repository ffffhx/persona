package inboxcontext

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A mention decided on an item stays decided on the item that follows it in the same chat (carryNeedsYouMentions).
// Every input here is made up, as in needs_you_alert_mentions_test.go: the old item is filed the way an owner deals
// with it without answering in the source, and the chat's next item lists the mentions a connector would still
// report as unanswered. The next item goes through the pass like any item, however the inbox came to hold it.

// mentionNext is the item the chat of prev starts once prev was dealt with: an id and a newest message of its own,
// the same source, account and chat, and the mentions the connector lists as unanswered.
func mentionNext(prev *alertItem, id, last string, mentions ...needsYouMention) *alertItem {
	it := alertChat(id, prev.source, prev.kind, func(it *alertItem) { it.mentions, it.mentionsKnown = mentions, true })
	it.last, it.account = last, prev.account
	it.connector = &assistantwire.InboxConnector{Thread: prev.connector.Thread, Tags: slices.Clone(prev.connector.Tags)}
	return it
}

// follow files prev, as an owner does who deals with it without answering in the source, and brings next in: the
// pass its arrival starts decides it.
func (b *alertBook) follow(prev, next *alertItem) {
	prev.done = true
	b.put(next)
}

// carry brings next in without a pass and gives it what the chat's other items decided, the way a pass does before
// the item's first decision: with the inbox's lock held.
func (b *alertBook) carry(next *alertItem) {
	b.items[next.id] = next
	l := alertLock{b}
	l.Lock()
	h := b.host()
	carryNeedsYouMentions(h, next, h.view(next))
	l.Unlock()
}

// mentionDelivered is a fake inbox with both rules on and a group item whose colleague's mention m1 reached a device.
func mentionDelivered(t *testing.T) (*alertBook, *alertItem) {
	b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
	first := mentionGroup(mentionBy("m1", needsYouSenderColleague))
	first.account = "account-1"
	b.put(first)
	b.wantDecision("g", "100", NeedsYouAlertSent, NeedsYouAlertMention, 1)
	return b, first
}

func TestNeedsYouMentionDecidedBeforeStaysDecidedOnTheChatsNextItem(t *testing.T) {
	t.Run("a message that follows does not bring the old mention back", func(t *testing.T) {
		b, first := mentionDelivered(t)
		b.follow(first, mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g2", "200", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)
		b.wantVerdicts("g2", map[string]string{"m1": needsYouMentionCarried})
		b.next("g2", "201") // and neither does the next one
		b.wantDecision("g2", "201", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)
	})

	t.Run("a mention that is new alerts at once, however recently the old item alerted", func(t *testing.T) {
		b, first := mentionDelivered(t) // delivered moments ago: on the old item its quiet time would still run
		b.follow(first, mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague), mentionBy("m2", needsYouSenderColleague)))
		b.wantDecision("g2", "200", NeedsYouAlertSent, NeedsYouAlertMention, 2)
		b.wantVerdicts("g2", map[string]string{"m1": needsYouMentionCarried, "m2": NeedsYouDeliverySent})
		if b.pushedFor("g2", "m2") != 1 || b.pushedFor("g2", "m1") != 0 {
			t.Errorf("pushes %+v, want the new item's alert named by the new mention alone", b.pushes)
		}
	})

	t.Run("a third item takes over what the second carried and what it decided itself", func(t *testing.T) {
		b, first := mentionDelivered(t)
		second := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague), mentionBy("m2", needsYouSenderColleague))
		b.follow(first, second)
		b.follow(second, mentionNext(second, "g3", "300", mentionBy("m1", needsYouSenderColleague), mentionBy("m2", needsYouSenderColleague)))
		b.wantDecision("g3", "300", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 2)
		b.wantVerdicts("g3", map[string]string{"m1": needsYouMentionCarried, "m2": needsYouMentionCarried})
	})

	t.Run("with the rule switched off nothing is carried and the item-level rule decides as before", func(t *testing.T) {
		b, first := mentionDelivered(t)
		b.byMessage = NeedsYouAlertModeOff
		b.follow(first, mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g2", "200", NeedsYouAlertSent, NeedsYouAlertMention, 2)
		b.wantVerdicts("g2", map[string]string{})
	})
}

// Only the ids of the decided mentions come along. When the old item alerted, whether the owner dealt with it, its
// decisions, its push and what became of it stay with the old item, and the old item keeps them.
func TestNeedsYouMentionCarryTakesNothingButTheIDs(t *testing.T) {
	b, first := mentionDelivered(t)
	first.read = true
	b.pass() // the pass sees that the owner read the alerted item
	old := first.mark.state
	if !old.Handled || old.AlertedAt.IsZero() || old.NotificationID == "" || len(old.Log) == 0 {
		t.Fatalf("the old item's marker %+v, want one that alerted, was dealt with and keeps its decision", old)
	}
	next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
	first.done = true
	b.carry(next)
	if next.mark == nil {
		t.Fatal("nothing was carried to the chat's next item")
	}
	got := next.mark.state
	if got.Of != "" || got.Reason != "" || got.Outcome != "" || got.NotificationID != "" || !got.At.IsZero() ||
		!got.AlertedAt.IsZero() || got.Handled || len(got.Log) != 0 || got.LogSeq != 0 {
		t.Errorf("the new item's marker is %+v, want nothing but the decided mentions", got)
	}
	if len(got.Mentions) != 1 || got.Mentions[0].ID != "m1" || got.Mentions[0].Verdict != needsYouMentionCarried || !got.Mentions[0].At.IsZero() {
		t.Errorf("carried mentions %+v, want m1 as decided before, without a time or a push's outcome", got.Mentions)
	}
	if at := needsYouMentionsRang(got.Mentions, true); !at.IsZero() {
		t.Errorf("the carried mention counts as an alert at %v, want none: it must not start a quiet time", at)
	}
	if kept := first.mark.state; len(kept.Mentions) != 1 || kept.Mentions[0].Verdict != NeedsYouDeliverySent || kept.Mentions[0].At.IsZero() ||
		!kept.AlertedAt.Equal(old.AlertedAt) || len(kept.Log) != len(old.Log) {
		t.Errorf("the old item's marker changed to %+v", kept)
	}
}

// Message ids mean the same message only within one source, account and chat: nothing is carried across them, to an
// item that has a marker already, or where no other item of the chat decided a mention.
func TestNeedsYouMentionCarryStaysWithinOneSourceAccountAndChat(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(next *alertItem)
	}{
		{"another source", func(next *alertItem) { next.source = "othersource" }},
		{"another account", func(next *alertItem) { next.account = "account-2" }},
		{"another chat", func(next *alertItem) { next.connector.Thread = "chat-other" }},
		{"a chat that is not known", func(next *alertItem) { next.connector = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, first := mentionDelivered(t)
			next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
			c.change(next)
			first.done = true
			b.carry(next)
			if next.mark != nil {
				t.Fatalf("carried %+v, want nothing", next.mark.state)
			}
		})
	}

	t.Run("another account's message with the same id alerts", func(t *testing.T) {
		b, first := mentionDelivered(t)
		next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
		next.account = "account-2"
		b.follow(first, next)
		b.wantDecision("g2", "200", NeedsYouAlertSent, NeedsYouAlertMention, 2)
		b.wantVerdicts("g2", map[string]string{"m1": NeedsYouDeliverySent})
	})

	t.Run("an item that has a marker keeps it", func(t *testing.T) {
		b, first := mentionDelivered(t)
		next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
		own := &NeedsYouAlertMark{}
		next.mark = own
		first.done = true
		b.carry(next)
		if next.mark != own || len(own.state.Mentions) != 0 {
			t.Errorf("the new item's own marker was replaced or written to: %+v", next.mark.state)
		}
	})

	t.Run("an old item that decided no mention leaves the new one as it is", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOff) // the rule was off: the item-level rule decided
		first := mentionGroup(mentionBy("m1", needsYouSenderColleague))
		b.put(first)
		b.byMessage = NeedsYouAlertModeOn
		next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
		first.done = true
		b.carry(next)
		if next.mark != nil {
			t.Fatalf("carried %+v, want nothing", next.mark.state)
		}
		b.pass() // decided for itself, as any new item
		b.wantDecision("g2", "200", NeedsYouAlertSent, NeedsYouAlertMention, 2)
	})

	t.Run("an old item that was never decided", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeOn)
		undecided := mentionGroup(mentionBy("m1", needsYouSenderColleague))
		b.items[undecided.id] = undecided
		next := mentionNext(undecided, "g2", "200", mentionBy("m1", needsYouSenderColleague))
		b.carry(next)
		if next.mark != nil || undecided.mark != nil {
			t.Errorf("carried %+v, want nothing", next.mark)
		}
	})
}

// No more than NeedsYouMentionsMax are taken over, and each id once.
func TestNeedsYouMentionCarryKeepsTheNewest(t *testing.T) {
	b, first := mentionDelivered(t)
	for i := range NeedsYouMentionsMax + 5 {
		first.mark.judgeMentions([]string{"old-" + strconv.Itoa(i)}, NeedsYouDeliverySent, first.mark.state.At)
	}
	next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
	first.done = true
	b.carry(next)
	if next.mark == nil || len(next.mark.state.Mentions) != NeedsYouMentionsMax {
		t.Fatalf("carried %+v, want the newest %d", next.mark, NeedsYouMentionsMax)
	}
	got := b.verdicts("g2")
	if len(got) != NeedsYouMentionsMax || got["old-"+strconv.Itoa(NeedsYouMentionsMax+4)] != needsYouMentionCarried {
		t.Errorf("carried %v, want %d different ids with the newest among them", got, NeedsYouMentionsMax)
	}
}

// Record mode carries the same way: what was recorded on the old item is not recorded again on the next one, a new
// mention is recorded at once, and recording beside the item-level rule leaves that rule's decision as it is.
func TestNeedsYouMentionCarryInRecordMode(t *testing.T) {
	t.Run("deciding with the alert in record mode", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeRecord, NeedsYouAlertModeOn)
		first := mentionGroup(mentionBy("m1", needsYouSenderColleague))
		b.put(first)
		b.wantDecision("g", "100", NeedsYouAlertRecorded, NeedsYouAlertMention, 0)
		b.follow(first, mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g2", "200", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 0)
		b.mentioned("g2", "201", mentionBy("m2", needsYouSenderColleague)) // moments after the old item's recorded alert
		b.wantDecision("g2", "201", NeedsYouAlertRecorded, NeedsYouAlertMention, 0)
		b.wantVerdicts("g2", map[string]string{"m1": needsYouMentionCarried, "m2": NeedsYouAlertRecorded})
	})

	t.Run("recording beside the item-level rule", func(t *testing.T) {
		b := mentionBook(t, NeedsYouAlertModeOn, NeedsYouAlertModeRecord)
		first := mentionGroup(mentionBy("m1", needsYouSenderColleague))
		b.put(first)
		b.wantVerdicts("g", map[string]string{"m1": NeedsYouAlertRecorded})
		b.follow(first, mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague)))
		b.wantDecision("g2", "200", NeedsYouAlertSent, NeedsYouAlertMention, 2) // the item-level rule rings as it always did
		b.wantVerdicts("g2", map[string]string{"m1": needsYouMentionCarried})   // the record says this rule would not
	})
}

// What was carried is stored with the item and still decides after it was read back.
func TestNeedsYouMentionCarriedIsReadBack(t *testing.T) {
	b, first := mentionDelivered(t)
	next := mentionNext(first, "g2", "200", mentionBy("m1", needsYouSenderColleague))
	first.done = true
	b.carry(next)
	data, err := next.mark.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if stored := string(data); !strings.Contains(stored, `"mentions":[{"id":"m1","verdict":"carried"}]`) {
		t.Fatalf("stored %s, want the carried mention with its id and verdict alone", stored)
	}
	var back NeedsYouAlertMark
	if err := back.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	if len(back.state.Mentions) != 1 || back.state.Mentions[0] != next.mark.state.Mentions[0] || !back.state.AlertedAt.IsZero() {
		t.Fatalf("read back %+v, want what was carried", back.state)
	}
	next.mark = &back
	b.pass()
	b.wantDecision("g2", "200", NeedsYouAlertSkipped, NeedsYouAlertMentionJudged, 1)
}

// Where an item's message ids are unique: its source, the account that read it and its chat.
func TestNeedsYouMentionScope(t *testing.T) {
	connector := &assistantwire.InboxConnector{Thread: "chat-1"}
	for _, c := range []struct {
		name string
		v    NeedsYouAlertItem
		want string
	}{
		{"a connector's item", NeedsYouAlertItem{source: "larkx", account: "a1", connector: connector}, "larkx\na1\nchat-1"},
		{"without an account", NeedsYouAlertItem{source: "larkx", connector: connector}, "larkx\n\nchat-1"},
		{"a Lark block", NeedsYouAlertItem{source: "lark", account: "1", lark: &assistantwire.InboxLark{FeedID: "feed-1"}}, "lark\n1\nfeed-1"},
		{"a group block", NeedsYouAlertItem{source: "larkx", group: &assistantwire.InboxGroup{Thread: "thread-1"}}, "larkx\n\nthread-1"},
		{"no source", NeedsYouAlertItem{account: "a1", connector: connector}, ""},
		{"no chat", NeedsYouAlertItem{source: "larkx", account: "a1"}, ""},
		{"a connector without a thread", NeedsYouAlertItem{source: "larkx", connector: &assistantwire.InboxConnector{}}, ""},
	} {
		if got := c.v.mentionScope(); got != c.want {
			t.Errorf("%s: scope %q, want %q", c.name, got, c.want)
		}
	}
	if a, b := (NeedsYouAlertItem{source: "larkx", account: "a1", connector: connector}).ReadBy("a2").mentionScope(),
		(NeedsYouAlertItem{source: "larkx", account: "a1", connector: connector}).mentionScope(); a == b {
		t.Errorf("two accounts share the scope %q", a)
	}
}
