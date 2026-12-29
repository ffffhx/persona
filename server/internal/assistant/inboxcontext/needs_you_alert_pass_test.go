package inboxcontext

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// alertEntry is one entry of a fake item's chain.
type alertEntry struct {
	kind, text, detail string
	at                 time.Time
}

// alertItem is the fake inbox's item: what the real one holds that a pass reads or writes.
type alertItem struct {
	id, source, kind, last string
	connector              *assistantwire.InboxConnector
	mail                   bool
	// inNeedsYou: sorted into "Needs you"; done: filed; takes: a processing conversation takes its new messages.
	inNeedsYou, done, takes               bool
	read, excluded, autoAgent, own, muted bool
	ownerResponse                         *connectorwire.OwnerResponse
	senderExternal                        *bool
	updatedAt, draftedAt                  time.Time
	title, sender, preview                string
	mark                                  *NeedsYouAlertMark
	chain                                 []alertEntry
}

// alertBook is a fake inbox handed to the pass the way the assistant hands over the real one. It checks the pass's
// use of the lock: what reads or writes an item runs under it, the owner's name, the claim, the push and the save do
// not.
type alertBook struct {
	t           *testing.T
	mode, quiet string
	mu          sync.Mutex
	locked      bool
	items       map[string]*alertItem
	hidden      map[string]bool
	born        time.Time
	hub         bool
	claimed     map[string]bool
	held        string // the hub's reason for keeping the next pushes back, "" to deliver them
	failNext    int    // requests to the hub that fail
	pushes      []assistantwire.Notification
	saved       map[string]int
}

func newAlertBook(t *testing.T, mode, quiet string) *alertBook {
	return &alertBook{t: t, mode: mode, quiet: quiet, items: map[string]*alertItem{}, born: time.Now().Add(-time.Minute), hub: true,
		claimed: map[string]bool{}, saved: map[string]int{}}
}

func (b *alertBook) host() NeedsYouAlertHost[*alertItem] {
	under := func(what string, want bool) {
		if b.locked != want {
			b.t.Errorf("%s ran with the lock held: %v, want %v", what, b.locked, want)
		}
	}
	return NeedsYouAlertHost[*alertItem]{
		Lock:       func() { b.mu.Lock(); b.locked = true },
		Unlock:     func() { b.locked = false; b.mu.Unlock() },
		Now:        time.Now,
		Lang:       func() i18n.Lang { return i18n.En },
		SourceName: func(source string) string { return "source " + source },
		Items:      func() map[string]*alertItem { under("Items", true); return b.items },
		View: func(it *alertItem) NeedsYouAlertItem {
			under("View", true)
			return NeedsYouAlertItem{ID: it.id, Last: it.last, Source: it.source, Kind: it.kind, Connector: it.connector, Mail: it.mail,
				InNeedsYou: it.inNeedsYou && !it.done, Open: !it.done, ConversationTakes: it.takes,
				Read: it.read, Excluded: it.excluded, AutoAgent: it.autoAgent, OwnerResponse: it.ownerResponse, SenderExternal: it.senderExternal,
				UpdatedAt: it.updatedAt, DraftedAt: it.draftedAt, Title: it.title, Sender: it.sender, Preview: it.preview, Mark: &it.mark}
		},
		Owner: func() string { under("Owner", false); return "owner" },
		Own:   func(it *alertItem, owner string) bool { under("Own", true); return it.own && owner == "owner" },
		Muted: func(it *alertItem) bool { under("Muted", true); return it.muted },
		OwnerActed: func(it *alertItem, since time.Time) bool {
			under("OwnerActed", true)
			return ChainStepSince(it.chain, since, func(e alertEntry) ChainStep { return ChainStep{kind: e.kind, at: e.at} },
				"sent", "self_replied", "confirmed", "rejected", "instructed", "done", "reopened")
		},
		Hidden: func(time.Time) map[string]bool { under("Hidden", true); return b.hidden },
		Note: func(it *alertItem, at time.Time, text, detail string) {
			under("Note", true)
			if n := len(it.chain); n > 0 && it.chain[n-1].kind == NeedsYouAlertChain && it.chain[n-1].text == text && it.chain[n-1].detail == detail {
				it.chain[n-1].at = at
				return
			}
			it.chain = append(it.chain, alertEntry{kind: NeedsYouAlertChain, at: at, text: text, detail: detail})
		},
		Hub: b.hub,
		Claim: func(id string) bool {
			under("Claim", false)
			if b.claimed[id] {
				return false
			}
			b.claimed[id] = true
			return true
		},
		Push: func(_ string, n assistantwire.Notification) (string, string) {
			under("Push", false)
			if b.failNext > 0 {
				b.failNext--
				return NeedsYouAlertPushOutcome(errors.New("the hub is away"), "", "")
			}
			b.pushes = append(b.pushes, n) // a push the hub keeps back is one it took
			if b.held != "" {
				return NeedsYouAlertPushOutcome(nil, "held", b.held)
			}
			return NeedsYouAlertPushOutcome(nil, "", "")
		},
		Save: func(items []*alertItem) {
			under("Save", false)
			for _, it := range items {
				b.saved[it.id]++
			}
		},
	}
}

// pass runs one pass, as an inbox change starts one.
func (b *alertBook) pass() {
	RunNeedsYouAlerts(b.mode, ParseNeedsYouAlertQuietList(b.quiet), b.born, b.host())
}

// put brings items in and runs the pass their arrival starts.
func (b *alertBook) put(items ...*alertItem) {
	for _, it := range items {
		b.items[it.id] = it
	}
	b.pass()
}

// next moves the item to a new, sorted, unread newest message and runs the pass.
func (b *alertBook) next(id, last string) {
	it := b.items[id]
	it.last, it.read = last, false
	b.pass()
}

// decided is the settled decision made for the item's messages up to of.
func (b *alertBook) decided(id, of string) NeedsYouAlertMark {
	b.t.Helper()
	it := b.items[id]
	if it == nil || it.mark == nil || it.mark.Of() != of || it.mark.Outcome() == NeedsYouAlertPending {
		b.t.Fatalf("%s: no settled decision for the messages up to %s: %+v", id, of, it)
	}
	return *it.mark
}

// entries are the item's alert chain entries, oldest first.
func (b *alertBook) entries(id string) []alertEntry {
	var out []alertEntry
	for _, e := range b.items[id].chain {
		if e.kind == NeedsYouAlertChain {
			out = append(out, e)
		}
	}
	return out
}

// alertChat is a sorted "Needs you" item as a chat connector hands it over: the kind as the connector wrote it, and
// the sender's and the chat's ids in its tags ("sender-<id>", "chat-<id>").
func alertChat(id, source, kind string, change func(*alertItem)) *alertItem {
	it := &alertItem{id: id, source: source, kind: kind, last: "100", inNeedsYou: true, updatedAt: time.Now(),
		title: "Example chat", sender: "Example Sender", preview: "hello",
		connector: &assistantwire.InboxConnector{Thread: "chat-" + id, Tags: []connectorwire.Tag{
			{Key: connectorwire.TagSender, Value: "sender-" + id}, {Key: connectorwire.TagChat, Value: "chat-" + id}}}}
	if change != nil {
		change(it)
	}
	return it
}

// alertWhy is the chain detail's first part for reason: why the item alerted or stayed quiet.
func alertWhy(reason string) string {
	_, detail := NeedsYouAlertChainCopy(i18n.En, NeedsYouAlertSkipped, reason, "", "")
	return detail
}

func alertBool(v bool) *bool { return &v }

// alertReply is the owner's own reply in the source, as the inbox keeps it on an item once a connector reported it.
func alertReply(position string) *connectorwire.OwnerResponse {
	return &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "On it", Position: position}
}

type alertWant struct{ outcome, reason string }

// checkDecisions compares the settled decisions for the messages up to of with want, by item.
func (b *alertBook) checkDecisions(of string, want map[string]alertWant) {
	b.t.Helper()
	for id, w := range want {
		if mark := b.decided(id, of); mark.Outcome() != w.outcome || mark.Reason() != w.reason {
			b.t.Errorf("%s: decided %s/%s, want %s/%s", id, mark.Outcome(), mark.Reason(), w.outcome, w.reason)
		}
	}
}

// When the alert is on, an item that enters "Needs you" in scope is pushed once: a decision-class push with its own
// id as the related key, opening the item, with no level of its own (the inbox names it when it sends). The marker
// and the chain keep the decision's reason (direct chat, mention), and the chain names the notification.
func TestNeedsYouAlertPassPushes(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.put(alertChat("dm", "larkx", "dm", nil), alertChat("mention", "larkx", "mention", nil), alertChat("group", "larkx", "group", nil))
	for id, reason := range map[string]string{"dm": NeedsYouAlertDM, "mention": NeedsYouAlertMention} {
		mark := b.decided(id, "100")
		wantID := NeedsYouAlertID(id, "100")
		if mark.Outcome() != NeedsYouAlertSent || mark.Reason() != reason || mark.NotificationID() != wantID || mark.AlertedAt().IsZero() {
			t.Errorf("%s: marker %+v, want sent/%s with notification %s", id, mark, reason, wantID)
		}
		if entries := b.entries(id); len(entries) != 1 || entries[0].detail != alertWhy(reason)+" · "+wantID {
			t.Errorf("%s: chain entries %+v, want one saying %q and naming %s", id, entries, alertWhy(reason), wantID)
		}
	}
	if mark := b.decided("group", "100"); mark.Outcome() != NeedsYouAlertSkipped || mark.NotificationID() != "" {
		t.Errorf("group: marker %+v, want skipped without a notification", mark)
	}
	if len(b.pushes) != 2 {
		t.Fatalf("pushed %+v, want the direct chat and the mention", b.pushes)
	}
	for _, n := range b.pushes {
		if n.GateClass != assistantwire.PushGateDecision || n.Level != "" || n.RelatedKey != n.ID || n.Title == "" ||
			!strings.Contains(n.Body, "hello") || n.Subtitle != "source larkx" {
			t.Errorf("push %+v: want a decision-class push keyed by its own id, with the chat's name, the source and the preview", n)
		}
		if n.Link == "" || !assistantwire.PushLinkOK(n.Link) || NeedsYouAlertID(strings.TrimPrefix(n.Link, "/inbox/"), "100") != n.ID {
			t.Errorf("push %s does not open its item: %q", n.ID, n.Link)
		}
	}
	for _, id := range []string{"dm", "mention", "group"} {
		if b.saved[id] == 0 {
			t.Errorf("%s: its decision was not saved", id)
		}
	}

	// The same messages seen again push nothing more.
	b.items["dm"].title = "Example chat, renamed"
	b.pass()
	if len(b.pushes) != 2 || len(b.entries("dm")) != 1 {
		t.Fatalf("the same messages were decided again: pushes %+v, entries %+v", b.pushes, b.entries("dm"))
	}
	// Further messages inside the quiet time push nothing either; the chain says the item alerted moments ago.
	b.next("dm", "101")
	if mark := b.decided("dm", "101"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertRecent {
		t.Fatalf("the next message decided %s/%s, want skipped/recent", mark.Outcome(), mark.Reason())
	}
	if len(b.pushes) != 2 {
		t.Fatalf("a message inside the quiet time pushed: %+v", b.pushes)
	}
}

// A push the hub holds back, a request that fails, an assistant without a hub and an alert the log already holds
// are each written down as what they are, with the decision's reason kept (only a duplicate replaces it). None of
// them rang, so none keeps the item's next message quiet: that one alerts.
func TestNeedsYouAlertPassOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		prepare, recover func(b *alertBook)
		outcome, reason  string
		hubSaid          string
		wantPushesThen   int // pushes the hub took once the next message alerted
	}{
		"sent": {outcome: NeedsYouAlertSent, reason: NeedsYouAlertDM, wantPushesThen: 1},
		"held by the hub": {
			prepare: func(b *alertBook) { b.held = "ln_p1" }, recover: func(b *alertBook) { b.held = "" },
			outcome: NeedsYouAlertHeld, reason: NeedsYouAlertDM, hubSaid: "ln_p1", wantPushesThen: 2, // the hub took the held push too
		},
		"request failed": {
			prepare: func(b *alertBook) { b.failNext = 1 },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertDM, hubSaid: "request_failed", wantPushesThen: 1,
		},
		"no hub": {
			prepare: func(b *alertBook) { b.hub = false }, recover: func(b *alertBook) { b.hub = true },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertDM, hubSaid: "no_hub", wantPushesThen: 1,
		},
		"duplicate": {
			prepare: func(b *alertBook) { b.claimed[NeedsYouAlertID("dm", "100")] = true },
			outcome: NeedsYouAlertSkipped, reason: NeedsYouAlertDuplicate, wantPushesThen: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newAlertBook(t, "on", "")
			if c.prepare != nil {
				c.prepare(b)
			}
			b.put(alertChat("dm", "larkx", "dm", nil))
			mark := b.decided("dm", "100")
			wantID := NeedsYouAlertID("dm", "100")
			if mark.Outcome() != c.outcome || mark.Reason() != c.reason || mark.NotificationID() != wantID {
				t.Fatalf("marker %+v, want %s/%s with notification %s", mark, c.outcome, c.reason, wantID)
			}
			if (c.outcome == NeedsYouAlertSent) == mark.AlertedAt().IsZero() {
				t.Fatalf("outcome %s with alerted_at %v: only an alert that rang starts the quiet time", c.outcome, mark.AlertedAt())
			}
			wantDetail := alertWhy(c.reason)
			if c.hubSaid != "" {
				wantDetail += " · " + c.hubSaid
			}
			wantDetail += " · " + wantID
			entries := b.entries("dm")
			if len(entries) != 1 || entries[0].detail != wantDetail {
				t.Fatalf("chain entries %+v, want one with detail %q", entries, wantDetail)
			}
			if wantText, _ := NeedsYouAlertChainCopy(i18n.En, c.outcome, c.reason, "", ""); entries[0].text != wantText {
				t.Fatalf("chain text %q, want %q", entries[0].text, wantText)
			}
			if b.saved["dm"] == 0 {
				t.Fatal("the settled decision was not saved")
			}

			// The next message: quiet after an alert that rang, alerted after one that did not.
			if c.recover != nil {
				c.recover(b)
			}
			b.next("dm", "101")
			next := b.decided("dm", "101")
			if c.outcome == NeedsYouAlertSent {
				if next.Outcome() != NeedsYouAlertSkipped || next.Reason() != NeedsYouAlertRecent {
					t.Fatalf("after an alert that rang, the next message decided %s/%s, want skipped/recent", next.Outcome(), next.Reason())
				}
			} else if next.Outcome() != NeedsYouAlertSent || next.Reason() != NeedsYouAlertDM {
				t.Fatalf("after an alert that did not ring (%s), the next message decided %s/%s, want sent/dm", name, next.Outcome(), next.Reason())
			}
			if len(b.pushes) != c.wantPushesThen {
				t.Fatalf("the hub took %d pushes in all, want %d: %+v", len(b.pushes), c.wantPushesThen, b.pushes)
			}
		})
	}
}

// What became of a push, as the hub's answer says it.
func TestNeedsYouAlertPushOutcome(t *testing.T) {
	for name, c := range map[string]struct {
		err               error
		missed, hubReason string
		outcome, hubSaid  string
	}{
		"delivered":                     {nil, "", "", NeedsYouAlertSent, ""},
		"the request failed":            {errors.New("away"), "", "", NeedsYouAlertFailed, "request_failed"},
		"a failure wins over a hold":    {errors.New("away"), "held", "ln_p1", NeedsYouAlertFailed, "request_failed"},
		"held with the hub's reason":    {nil, "held", "ln_p1", NeedsYouAlertHeld, "ln_p1"},
		"missed without a hub's reason": {nil, "hub_away", "", NeedsYouAlertHeld, "hub_away"},
	} {
		if outcome, hubSaid := NeedsYouAlertPushOutcome(c.err, c.missed, c.hubReason); outcome != c.outcome || hubSaid != c.hubSaid {
			t.Errorf("%s: %s/%q, want %s/%q", name, outcome, hubSaid, c.outcome, c.hubSaid)
		}
	}
}

// The log's record of an alert names the item and says what became of the push: a failed request with its error, a
// push kept back with the hub's word, a delivered one with neither.
func TestNeedsYouAlertRecord(t *testing.T) {
	n := assistantwire.Notification{ID: "inbox-needs-you-item-1-abc", Title: "Needs you: Example chat", Body: "Ann: hello", Level: assistantwire.LevelP0}
	for name, c := range map[string]struct {
		outcome      string
		err          error
		held         bool
		hubReason    string
		wantHeld     bool
		wantReason   string
		wantFailed   bool
		wantDelivery string
	}{
		"sent":                        {NeedsYouAlertSent, nil, false, "", false, "", false, ""},
		"held by the hub":             {NeedsYouAlertHeld, nil, true, "ln_p1", true, "ln_p1", false, ""},
		"missed, not held by grading": {NeedsYouAlertHeld, nil, false, "muted", false, "muted", false, ""},
		"request failed":              {NeedsYouAlertFailed, errors.New("the hub is away"), false, "", false, "", true, "the hub is away"},
		// Only the outcome decides which of the hub's words the record keeps.
		"sent, with words of the hub's":   {NeedsYouAlertSent, nil, true, "ln_p1", false, "", false, ""},
		"failed, with words of the hub's": {NeedsYouAlertFailed, errors.New("timeout"), true, "ln_p1", false, "", true, "timeout"},
	} {
		rec := NeedsYouAlertRecord(n, "item-1", "inbox_needs_you", c.outcome, c.err, c.held, c.hubReason)
		if string(rec.ID) != n.ID || rec.Kind != assistantwire.NotificationKindNotifyUser || rec.Source != "inbox_needs_you" ||
			rec.Title != n.Title || rec.Body != n.Body || rec.PushLevel != assistantwire.LevelP0 || rec.InboxItemID != "item-1" || !rec.At.IsZero() {
			t.Errorf("%s: record %+v, want the push's id, words and level, and the item's id", name, rec)
		}
		if rec.Held != c.wantHeld || rec.HeldReason != c.wantReason || rec.DeliveryFailed != c.wantFailed || rec.DeliveryReason != c.wantDelivery {
			t.Errorf("%s: record %+v, want held %v (%q) failed %v (%q)", name, rec, c.wantHeld, c.wantReason, c.wantFailed, c.wantDelivery)
		}
	}
	// A push that named no level (inside the owner's quiet hours) is recorded with none.
	n.Level = ""
	if rec := NeedsYouAlertRecord(n, "item-1", "inbox_needs_you", NeedsYouAlertSent, nil, false, ""); rec.PushLevel != "" || rec.InboxItemID != "item-1" {
		t.Errorf("no level: record %+v, want no push level and the item's id", rec)
	}
}

// The alert opens its item: the push carries the item's page as its link, for an id with a colon too (a connector
// item's "<source>:<hex>"), and never a link the hub would drop.
func TestNeedsYouAlertPassOpensTheItem(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.put(alertChat("larkx:0123456789abcdef", "larkx", "dm", nil))
	b.decided("larkx:0123456789abcdef", "100")
	if len(b.pushes) != 1 || b.pushes[0].Link != "/inbox/larkx:0123456789abcdef" || !assistantwire.PushLinkOK(b.pushes[0].Link) {
		t.Fatalf("pushes %+v, want one that opens /inbox/larkx:0123456789abcdef", b.pushes)
	}
	for link, want := range map[string]bool{
		"/inbox/larkx:0123456789abcdef": true, "/reviews/2026-W49": true,
		"inbox/x": false, "//example.com/x": false, "/inbox/a b": false, "/inbox/a?b=c": false, "/inbox/a%3Ab": false, "/inbox/../x": false,
	} {
		if got := assistantwire.PushLinkOK(link); got != want {
			t.Errorf("PushLinkOK(%q) = %v, want %v", link, got, want)
		}
	}
	if n := NeedsYouAlertNotification(i18n.En, "a b", "Chat", "", "hello", "", "", "n1"); n.Link != "" {
		t.Errorf("an id the hub would refuse as a path still got a link: %q", n.Link)
	}
}

// The push's words: the chat's name and who wrote, clipped; the sender stands in for a chat without a name, the
// summary for a message without a preview.
func TestNeedsYouAlertNotification(t *testing.T) {
	long := strings.Repeat("x", 200)
	for name, c := range map[string]struct {
		title, sender, preview, summary string
		wantTitle, wantBody             string
	}{
		"chat, sender and preview":           {"Example chat", "Ann", "hello\nthere", "", "Example chat", "Ann: hello there"},
		"no chat name: the sender titles it": {"", "Ann", "hello", "", "Ann", "hello"},
		"the sender is the chat's name":      {"Ann", "Ann", "hello", "", "Ann", "hello"},
		"no preview: the summary":            {"Example chat", "", "", "Asks for the estimate", "Example chat", "Asks for the estimate"},
		"nothing to say":                     {"Example chat", "Ann", "", "", "Example chat", ""},
	} {
		n := NeedsYouAlertNotification(i18n.En, "item-1", c.title, c.sender, c.preview, c.summary, "Chat source", "n1")
		if !strings.Contains(n.Title, c.wantTitle) || n.Body != c.wantBody || n.ID != "n1" || n.RelatedKey != "n1" || n.Subtitle != "Chat source" {
			t.Errorf("%s: %+v, want a title naming %q and the body %q", name, n, c.wantTitle, c.wantBody)
		}
	}
	// Long words are cut to 60 runes of the chat's name, 40 of the sender's and 140 of the preview, each with an ellipsis.
	n := NeedsYouAlertNotification(i18n.En, "item-1", long, long, long, "", "", "n1")
	if !strings.Contains(n.Title, strings.Repeat("x", 60)+"…") || strings.Contains(n.Title, strings.Repeat("x", 61)) {
		t.Errorf("the title is not the chat's first 60 runes and an ellipsis: %q", n.Title)
	}
	if want := strings.Repeat("x", 40) + "…: " + strings.Repeat("x", 140) + "…"; n.Body != want {
		t.Errorf("the body is %q, want %q", n.Body, want)
	}
}

// In record mode every item that enters "Needs you" gets its decision and the reason on its chain, once, and no
// device is alerted: a person's direct chat and a personal mention would have alerted, the rest says why not. A
// duplicate the list hides is not a row of its own and is not decided.
func TestNeedsYouAlertPassRecordsDecisions(t *testing.T) {
	b := newAlertBook(t, "record", "")
	b.hidden = map[string]bool{"hidden": true}
	b.put(
		alertChat("dm", "larkx", "dm", nil),
		alertChat("mention", "larkx", "mention", nil),
		alertChat("group", "larkx", "group", nil),
		alertChat("other-mention", "larkcli", "mention", nil),
		alertChat("read", "larkx", "dm", func(it *alertItem) { it.read = true }),
		alertChat("own", "larkx", "dm", func(it *alertItem) { it.own = true }),
		alertChat("excluded", "larkx", "dm", func(it *alertItem) { it.excluded = true }),
		alertChat("muted", "larkx", "dm", func(it *alertItem) { it.muted = true }),
		alertChat("auto-agent", "larkx", "dm", func(it *alertItem) { it.autoAgent = true }),
		alertChat("hidden", "larkx", "dm", nil),
		&alertItem{id: "mail", source: "mail", kind: "mail", mail: true, inNeedsYou: true, updatedAt: time.Now(), title: "Shop", sender: "shop@example.com"},
	)
	for id, want := range map[string]alertWant{
		"dm":            {NeedsYouAlertRecorded, NeedsYouAlertDM},
		"mention":       {NeedsYouAlertRecorded, NeedsYouAlertMention},
		"group":         {NeedsYouAlertSkipped, NeedsYouAlertGroupNoMention},
		"other-mention": {NeedsYouAlertSkipped, NeedsYouAlertMentionUnverified},
		"read":          {NeedsYouAlertSkipped, NeedsYouAlertRead},
		"own":           {NeedsYouAlertSkipped, NeedsYouAlertOwn},
		"excluded":      {NeedsYouAlertSkipped, NeedsYouAlertExcluded},
		"muted":         {NeedsYouAlertSkipped, NeedsYouAlertMuted},
		"auto-agent":    {NeedsYouAlertSkipped, NeedsYouAlertAutoAgent},
		"mail":          {NeedsYouAlertSkipped, NeedsYouAlertMail},
	} {
		of := "100"
		if id == "mail" {
			of = "-" // an item without a newest message is decided once all the same
		}
		mark := b.decided(id, of)
		if mark.Outcome() != want.outcome || mark.Reason() != want.reason {
			t.Errorf("%s: decided %s/%s, want %s/%s", id, mark.Outcome(), mark.Reason(), want.outcome, want.reason)
		}
		if (mark.Outcome() == NeedsYouAlertRecorded) == mark.AlertedAt().IsZero() {
			t.Errorf("%s: outcome %s with alerted_at %v", id, mark.Outcome(), mark.AlertedAt())
		}
		if entries := b.entries(id); len(entries) != 1 || entries[0].text == "" || entries[0].detail == "" {
			t.Errorf("%s: chain entries %+v, want one with text and reason", id, entries)
		}
		if b.saved[id] != 1 {
			t.Errorf("%s: saved %d times, want once", id, b.saved[id])
		}
	}
	if it := b.items["hidden"]; it.mark != nil || len(it.chain) != 0 {
		t.Errorf("a hidden duplicate was decided: %+v, chain %+v", it.mark, it.chain)
	}
	if len(b.pushes) != 0 {
		t.Fatalf("record mode pushed %+v", b.pushes)
	}

	// Another pass over the same messages decides nothing again.
	b.items["dm"].title = "Example chat, renamed"
	b.pass()
	if entries := b.entries("dm"); len(entries) != 1 || b.saved["dm"] != 1 {
		t.Fatalf("the same messages were decided again: %+v, saved %d times", entries, b.saved["dm"])
	}
}

// What was already in "Needs you" when the process started never alerts: a restart or the first rollout does not
// ring for the backlog. It is written down as such. A draft made since counts as when the item entered.
func TestNeedsYouAlertPassSkipsWhatWaitedBeforeStart(t *testing.T) {
	b := newAlertBook(t, "record", "")
	b.born = time.Now().Add(time.Hour)
	b.put(
		alertChat("dm", "larkx", "dm", nil),
		alertChat("drafted-since", "larkx", "dm", func(it *alertItem) { it.draftedAt = time.Now().Add(2 * time.Hour) }),
	)
	b.checkDecisions("100", map[string]alertWant{
		"dm":            {NeedsYouAlertSkipped, NeedsYouAlertOld},
		"drafted-since": {NeedsYouAlertRecorded, NeedsYouAlertDM},
	})
}

// The do-not-alert list keeps a sender or a chat quiet by its id. It is the only thing that does for an external
// contact or a bot: larkx hands a bot's one-to-one chat over as a direct message like a person's, so a bot or an
// external contact that is not listed alerts (a known limit; record mode shows which chats to list).
func TestNeedsYouAlertPassQuietList(t *testing.T) {
	b := newAlertBook(t, "record", "chat-bot, sender-ext")
	b.put(
		alertChat("bot", "larkx", "dm", nil),          // a bot's chat as larkx writes it; its chat is listed
		alertChat("ext", "larkx", "dm", nil),          // an external contact; the sender is listed
		alertChat("unlisted-bot", "larkx", "dm", nil), // the same shape, not listed: alerts
	)
	b.checkDecisions("100", map[string]alertWant{
		"bot":          {NeedsYouAlertSkipped, NeedsYouAlertListed},
		"ext":          {NeedsYouAlertSkipped, NeedsYouAlertListed},
		"unlisted-bot": {NeedsYouAlertRecorded, NeedsYouAlertDM},
	})
}

// An item that alerted stays quiet for further messages while the owner has not dealt with it, for
// NeedsYouAlertCooldown: three messages in a row are one alert.
func TestNeedsYouAlertPassCooldown(t *testing.T) {
	alerted := func(t *testing.T) (*alertBook, NeedsYouAlertMark) {
		b := newAlertBook(t, "record", "")
		b.put(alertChat("dm", "larkx", "dm", nil))
		first := b.decided("dm", "100")
		if first.Outcome() != NeedsYouAlertRecorded || first.AlertedAt().IsZero() {
			t.Fatalf("first decision %+v, want an alert", first)
		}
		return b, first
	}

	t.Run("a new message within the quiet time does not alert again", func(t *testing.T) {
		b, first := alerted(t)
		b.next("dm", "101")
		second := b.decided("dm", "101")
		if second.Outcome() != NeedsYouAlertSkipped || second.Reason() != NeedsYouAlertRecent {
			t.Fatalf("decided %s/%s, want skipped/recent", second.Outcome(), second.Reason())
		}
		if !second.AlertedAt().Equal(first.AlertedAt()) {
			t.Fatalf("the quiet time restarted: %v, want %v", second.AlertedAt(), first.AlertedAt())
		}
		b.next("dm", "102")
		if third := b.decided("dm", "102"); third.Reason() != NeedsYouAlertRecent {
			t.Fatalf("the third message decided %s/%s, want skipped/recent", third.Outcome(), third.Reason())
		}
		// Two quiet decisions in a row are one chain entry beside the alert's.
		if entries := b.entries("dm"); len(entries) != 2 {
			t.Fatalf("chain entries %+v, want the alert and one quiet entry", entries)
		}
	})

	t.Run("a new message after the quiet time alerts again", func(t *testing.T) {
		b, first := alerted(t)
		b.items["dm"].mark.state.AlertedAt = time.Now().Add(-NeedsYouAlertCooldown - time.Minute)
		b.next("dm", "101")
		second := b.decided("dm", "101")
		if second.Outcome() != NeedsYouAlertRecorded || !second.AlertedAt().After(first.AlertedAt().Add(-time.Second)) {
			t.Fatalf("decided %+v, want a new alert", second)
		}
	})

	t.Run("a new message after the owner read it alerts again", func(t *testing.T) {
		b, _ := alerted(t)
		b.items["dm"].read = true
		b.pass()
		if !b.items["dm"].mark.Handled() {
			t.Fatal("the pass did not note that the owner read the alerted item")
		}
		b.next("dm", "101") // unread again
		if second := b.decided("dm", "101"); second.Outcome() != NeedsYouAlertRecorded {
			t.Fatalf("decided %s/%s, want a new alert", second.Outcome(), second.Reason())
		}
	})

	t.Run("a new message after the owner replied alerts again", func(t *testing.T) {
		b, _ := alerted(t)
		b.items["dm"].chain = append(b.items["dm"].chain, alertEntry{kind: "sent", at: time.Now()})
		b.pass()
		b.next("dm", "101")
		if second := b.decided("dm", "101"); second.Outcome() != NeedsYouAlertRecorded {
			t.Fatalf("decided %s/%s, want a new alert", second.Outcome(), second.Reason())
		}
	})
}

// The owner's step on the chain counts from the alert on, and only a step of the kinds named.
func TestChainStepSince(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	stepOf := func(s ChainStep) ChainStep { return s }
	chain := []ChainStep{{kind: "sent", at: t0}, {kind: "received", at: t0.Add(time.Minute)}, {kind: "alert", at: t0.Add(2 * time.Minute)},
		{kind: "done", at: t0.Add(3 * time.Minute)}, {kind: "received", at: t0.Add(4 * time.Minute)}}
	for name, c := range map[string]struct {
		since time.Time
		kinds []string
		want  bool
	}{
		"a step after it":                      {t0.Add(2 * time.Minute), []string{"sent", "done"}, true},
		"a step at the very time":              {t0.Add(3 * time.Minute), []string{"done"}, true},
		"only steps before it":                 {t0.Add(210 * time.Second), []string{"sent", "done"}, false},
		"another kind since":                   {t0.Add(2 * time.Minute), []string{"sent"}, false},
		"no kind named":                        {t0, nil, false},
		"the oldest entry counts from its own": {t0, []string{"sent"}, true},
	} {
		if got := ChainStepSince(chain, c.since, stepOf, c.kinds...); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if ChainStepSince(nil, t0, stepOf, "sent") {
		t.Error("an empty chain holds a step")
	}
}

// A written reply to the item's newest message is an answer; a reaction, or a response that names no position, is not.
func TestNeedsYouAlertOwnerReplied(t *testing.T) {
	for name, c := range map[string]struct {
		r    *connectorwire.OwnerResponse
		want bool
	}{
		"none":                  {nil, false},
		"a reply":               {alertReply("101"), true},
		"a reply without where": {&connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "On it"}, false},
		"a reaction":            {&connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: "OK", Position: "reaction:m1:OK"}, false},
	} {
		if got := NeedsYouAlertOwnerReplied(c.r); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// An item whose newest message the owner already answered in the source does not ring: the connector's report of the
// reply can reach the inbox before the item is decided (someone asks, the owner answers within seconds). The chain
// says why. A reaction is not an answer and rings as before; once the other side writes again the reply is off the
// item and the new message rings as any other.
func TestNeedsYouAlertPassQuietOnceTheOwnerReplied(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.put(
		alertChat("answered", "larkx", "mention", func(it *alertItem) { it.ownerResponse = alertReply("101") }),
		alertChat("reacted", "larkx", "mention", func(it *alertItem) {
			it.ownerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: "OK", Position: "reaction:m1:OK"}
		}),
	)
	if mark := b.decided("answered", "100"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertReplied ||
		mark.NotificationID() != "" || !mark.AlertedAt().IsZero() {
		t.Fatalf("answered: marker %+v, want skipped/replied without a notification", mark)
	}
	if entries := b.entries("answered"); len(entries) != 1 || entries[0].detail != alertWhy(NeedsYouAlertReplied) {
		t.Fatalf("answered: chain entries %+v, want one saying the owner already replied", entries)
	}
	if mark := b.decided("reacted", "100"); mark.Outcome() != NeedsYouAlertSent || mark.Reason() != NeedsYouAlertMention {
		t.Fatalf("reacted: marker %+v, want sent/mention: a reaction is not an answer", mark)
	}
	if len(b.pushes) != 1 || b.pushes[0].ID != NeedsYouAlertID("reacted", "100") {
		t.Fatalf("pushed %+v, want the reacted item alone", b.pushes)
	}

	// The other side mentions the owner again: the reply went with the new message.
	b.items["answered"].ownerResponse = nil
	b.next("answered", "102")
	if mark := b.decided("answered", "102"); mark.Outcome() != NeedsYouAlertSent || mark.Reason() != NeedsYouAlertMention {
		t.Fatalf("the next mention decided %s/%s, want sent/mention", mark.Outcome(), mark.Reason())
	}
	if len(b.pushes) != 2 {
		t.Fatalf("pushed %+v, want the next mention too", b.pushes)
	}
}

// A direct chat stays quiet when the connector identifies the sender as external, and the chain says why. An unknown
// sender remains eligible: a connector that does not say leaves the sender not known, which rings as it did before the
// field, an outside contact too. A kind the scope already keeps quiet keeps its own reason.
// Group mentions are not judged by this word: TestNeedsYouAlertPassGroupMentionIsNotJudgedByTheLastSpeaker.
func TestNeedsYouAlertPassDirectChatStaysQuietForAnExternalSender(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.put(
		alertChat("outside", "larkx", "dm", func(it *alertItem) { it.senderExternal = alertBool(true) }),
		alertChat("colleague", "larkx", "dm", func(it *alertItem) { it.senderExternal = alertBool(false) }),
		alertChat("unknown", "larkx", "dm", nil),
		alertChat("named-bot", "larkcli", "bot", func(it *alertItem) { it.senderExternal = alertBool(true) }),
	)
	b.checkDecisions("100", map[string]alertWant{
		"outside":   {NeedsYouAlertSkipped, NeedsYouAlertExternal},
		"colleague": {NeedsYouAlertSent, NeedsYouAlertDM},
		"unknown":   {NeedsYouAlertSent, NeedsYouAlertDM},
		"named-bot": {NeedsYouAlertSkipped, NeedsYouAlertBot},
	})
	if entries := b.entries("outside"); len(entries) != 1 || entries[0].detail != alertWhy(NeedsYouAlertExternal) {
		t.Errorf("outside: chain entries %+v, want one saying the sender is outside the organization", entries)
	}
	if len(b.pushes) != 2 {
		t.Fatalf("pushed %+v, want the colleague and the sender not known", b.pushes)
	}
}

// A group mention is not judged by who spoke last. The connector's word is about the newest message's sender, and a
// group item is a mention for any unanswered message that mentions the owner, so the stories below reach the inbox as
// the same item with a different last speaker. Each is written down as a mention, never as an outside sender: a
// colleague's mention that an outside contact answered is not lost.
//
// What this does not do is tell an outside contact's mention apart. The rows marked "gap" are mentions the owner
// should not be alerted for, and they are written down as alerts all the same: this is no exclusion of outside
// contacts, and it stays one until a connector says who mentioned the owner. The test runs in record mode, the only
// mode the rule is meant for meanwhile.
func TestNeedsYouAlertPassGroupMentionIsNotJudgedByTheLastSpeaker(t *testing.T) {
	b := newAlertBook(t, "record", "")
	mention := func(id string, lastSpeakerOutside *bool) *alertItem {
		return alertChat(id, "larkx", "mention", func(it *alertItem) { it.senderExternal = lastSpeakerOutside })
	}
	b.put(
		mention("colleague-then-outside", alertBool(true)),  // a colleague mentions the owner, an outside contact speaks next
		mention("outside-then-colleague", alertBool(false)), // gap: an outside contact mentions the owner, a colleague speaks next
		mention("both-mention", alertBool(true)),            // a colleague and an outside contact both mention the owner
		mention("outside-alone", alertBool(true)),           // gap: the only message is an outside contact's mention
		mention("not-known", nil),                           // the connector does not say who the last speaker is
	)
	for _, id := range []string{"colleague-then-outside", "outside-then-colleague", "both-mention", "outside-alone", "not-known"} {
		mark := b.decided(id, "100")
		if mark.Outcome() != NeedsYouAlertRecorded || mark.Reason() != NeedsYouAlertMention || mark.NotificationID() != "" {
			t.Errorf("%s: marker %+v, want recorded/mention without a notification", id, mark)
		}
		if entries := b.entries(id); len(entries) != 1 || entries[0].detail != alertWhy(NeedsYouAlertMention) {
			t.Errorf("%s: chain entries %+v, want one saying the owner was mentioned", id, entries)
		}
	}

	// The other order of events: the mention was decided before the next speaker wrote. Their message is one more of
	// an item that just alerted, and is quiet for that, not for who wrote it.
	b.items["not-known"].senderExternal = alertBool(true)
	b.next("not-known", "101")
	if mark := b.decided("not-known", "101"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertRecent {
		t.Errorf("an outside contact's answer after the decision: decided %s/%s, want skipped/recent", mark.Outcome(), mark.Reason())
	}
	if len(b.pushes) != 0 {
		t.Fatalf("record mode pushed %+v", b.pushes)
	}
}

// alertJoined makes the item one whose earlier messages (up to 100) were decided at before, and 101 just joined.
func alertJoined(it *alertItem, before time.Time) {
	it.last = "101"
	it.mark = &NeedsYouAlertMark{state: needsYouAlertMark{Of: "100", Reason: NeedsYouAlertGroupNoMention, Outcome: NeedsYouAlertSkipped, At: before}}
}

// The same holds for a message that joins an item its processing conversation takes new messages for
// (TestNeedsYouAlertPassDecidesAMentionThatJoinsAHandledItem): a mention is decided as a mention whoever spoke last,
// and a direct message from an outside contact stays quiet.
func TestNeedsYouAlertPassJudgesAJoiningMessageBySenderOnlyInADirectChat(t *testing.T) {
	b := newAlertBook(t, "record", "")
	before := time.Now().Add(-time.Hour).UTC()
	// The item's conversation concluded it as FYI and still takes its messages; the connector says the sender of the
	// message that joined is an outside contact.
	concluded := func(it *alertItem) {
		alertJoined(it, before)
		it.inNeedsYou, it.takes, it.senderExternal = false, true, alertBool(true)
	}
	b.put(alertChat("concluded-mention", "larkx", "mention", concluded), alertChat("concluded-dm", "larkx", "dm", concluded))
	b.checkDecisions("101", map[string]alertWant{
		"concluded-mention": {NeedsYouAlertRecorded, NeedsYouAlertMention},
		"concluded-dm":      {NeedsYouAlertSkipped, NeedsYouAlertExternal},
	})
	if len(b.pushes) != 0 {
		t.Fatalf("record mode pushed %+v", b.pushes)
	}
}

// The do-not-alert list is matched in a group mention as it was: by the chat's id, and by the id of the newest
// message's sender. That sender is the last speaker again and need not be the one who mentioned the owner; the list
// is the owner's own, and nothing it kept quiet alerts now. An outside last speaker who is not listed leaves the
// mention an alert.
func TestNeedsYouAlertPassQuietListInAGroupMention(t *testing.T) {
	b := newAlertBook(t, "record", "chat-listed-chat, sender-listed-speaker")
	outside := func(it *alertItem) { it.senderExternal = alertBool(true) }
	b.put(
		alertChat("listed-chat", "larkx", "mention", outside),
		alertChat("listed-speaker", "larkx", "mention", outside),
		alertChat("unlisted", "larkx", "mention", outside),
	)
	b.checkDecisions("100", map[string]alertWant{
		"listed-chat":    {NeedsYouAlertSkipped, NeedsYouAlertListed},
		"listed-speaker": {NeedsYouAlertSkipped, NeedsYouAlertListed},
		"unlisted":       {NeedsYouAlertRecorded, NeedsYouAlertMention},
	})
}

// A new mention or direct message that joins an item its processing conversation takes new messages for is decided
// once, whatever tier the item had: triage never sorts that message, so the item's section does not move for it, and
// it used never to ring. A colleague's mention on an item the conversation had concluded as FYI rings; so does a
// direct message on one it is still working on. Group talk that does not mention the owner stays as it was, and so
// does an FYI item no conversation holds: its new message is sorted by triage, and rings if that makes it Needs you.
func TestNeedsYouAlertPassDecidesAMentionThatJoinsAHandledItem(t *testing.T) {
	b := newAlertBook(t, "on", "")
	before := time.Now().Add(-time.Hour).UTC()
	taken := func(it *alertItem) {
		alertJoined(it, before)
		it.inNeedsYou, it.takes = false, true
	}
	b.put(
		alertChat("concluded-mention", "larkx", "mention", taken),
		alertChat("working-dm", "larkx", "dm", taken),
		alertChat("concluded-group", "larkx", "group", taken),
		alertChat("fyi-mention", "larkx", "mention", func(it *alertItem) {
			alertJoined(it, before)
			it.inNeedsYou = false
		}),
	)
	for id, reason := range map[string]string{"concluded-mention": NeedsYouAlertMention, "working-dm": NeedsYouAlertDM} {
		mark := b.decided(id, "101")
		if mark.Outcome() != NeedsYouAlertSent || mark.Reason() != reason || mark.NotificationID() != NeedsYouAlertID(id, "101") {
			t.Errorf("%s: marker %+v, want sent/%s for the message that joined", id, mark, reason)
		}
	}
	for _, id := range []string{"concluded-group", "fyi-mention"} {
		if mark := b.items[id].mark; mark == nil || mark.Of() != "100" || !mark.At().Equal(before) || len(b.entries(id)) != 0 {
			t.Errorf("%s: decided again (%+v, entries %+v), want it left as it was", id, mark, b.entries(id))
		}
	}
	if len(b.pushes) != 2 {
		t.Fatalf("pushed %+v, want the mention and the direct message that joined", b.pushes)
	}

	// The same messages seen again decide nothing more.
	b.items["concluded-mention"].title = "Example chat, renamed"
	b.pass()
	if len(b.pushes) != 2 || len(b.entries("concluded-mention")) != 1 {
		t.Fatalf("the same messages were decided again: pushes %+v, entries %+v", b.pushes, b.entries("concluded-mention"))
	}
}

// A new version alerts nobody for what was already there. An item that only the new rule makes due (a mention on an
// item its conversation concluded) is decided once as old. An item alerted before the restart that holds the owner's
// reply may be filed, or given a to-do, after it. Neither moves its newest message, so neither is decided again, and
// nothing rings.
func TestNeedsYouAlertPassStaysQuietForWhatWasThereBeforeARestart(t *testing.T) {
	b := newAlertBook(t, "on", "")
	b.born = time.Now().Add(time.Hour) // everything below was in the inbox before this process started
	before := time.Now().Add(-time.Hour).UTC()
	alerted := func(it *alertItem) {
		it.mark = &NeedsYouAlertMark{state: needsYouAlertMark{Of: "100", Reason: NeedsYouAlertDM, Outcome: NeedsYouAlertSent,
			NotificationID: NeedsYouAlertID(it.id, "100"), At: before, AlertedAt: before}}
		it.ownerResponse, it.draftedAt = alertReply("101"), before
	}
	b.put(
		alertChat("concluded", "larkx", "mention", func(it *alertItem) { it.inNeedsYou, it.takes = false, true }),
		alertChat("answered", "larkx", "dm", alerted),
		alertChat("promised", "larkx", "dm", alerted),
	)
	if mark := b.decided("concluded", "100"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertOld {
		t.Fatalf("concluded: decided %s/%s, want skipped/old", mark.Outcome(), mark.Reason())
	}

	// The reply each item holds is judged: one is filed on it, the other stays in "Needs you" with a to-do offered.
	b.items["answered"].done = true
	b.items["promised"].draftedAt = time.Now()
	b.pass()
	for _, id := range []string{"answered", "promised"} {
		if mark := b.items[id].mark; mark == nil || mark.Of() != "100" || !mark.At().Equal(before) || len(b.entries(id)) != 0 {
			t.Errorf("%s: decided again after its reply was judged (%+v, entries %+v)", id, mark, b.entries(id))
		}
	}
	if len(b.pushes) != 0 {
		t.Fatalf("a restart pushed %+v", b.pushes)
	}
}
