package inboxcontext

import (
	"cmp"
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
	account                string // the account that read it
	connector              *assistantwire.InboxConnector
	mail                   bool
	// inNeedsYou: sorted into "Needs you"; done: filed; takes: a processing conversation takes its new messages.
	inNeedsYou, done, takes               bool
	read, excluded, autoAgent, own, muted bool
	ownerResponse                         *connectorwire.OwnerResponse
	senderExternal                        *bool
	// senderKind is the kind the connector confirmed of whoever wrote the newest message, alertNoKind for none.
	// Left empty, the fixture goes by senderExternal (newestKind).
	senderKind                      string
	updatedAt                       time.Time
	title, sender, preview, summary string
	mentions                        []needsYouMention // the unanswered messages that mention the owner, when the connector reported them
	mentionsKnown                   bool
	mark                            *NeedsYouAlertMark
	chain                           []alertEntry // the inbox's own entries: a pass never writes one
	noted                           int          // how often the pass told the inbox that the item's listing changed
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
	born        time.Time // when the alert's period began
	sinceAsked  int       // how often a pass asked for it
	hub         bool
	claimed     map[string]bool
	held        string // the hub's reason for keeping the next pushes back, "" to deliver them
	failNext    int    // requests to the hub that fail
	byMessage   string // the mode of the message-by-message rule for group mentions
	delivery    string // what is known of where the next pushes went, "" for what the outcome says
	pushes      []assistantwire.Notification
	saved       map[string]int

	logUnread     bool   // the notifications log cannot be read
	claimedBefore bool   // every alert was claimed before in this process and its record is not written yet
	said          string // what the next pushes' answer says of where they went, "" for what the outcome says

	// answer is the hub's answer to the next pushes, read as the assistant reads it (NeedsYouAlertPushed), with missed
	// as its push grading says why the push reached no device; nil for what held, delivery and said make up.
	answer *assistantwire.NotifyResult
	missed string

	// storeDown: no store takes the record a push writes, so it is held unsaved (unsaved, by notification id) until
	// the test saves it by clearing unsaved, as a later write of the log does.
	storeDown bool
	unsaved   map[string]bool
}

func newAlertBook(t *testing.T, mode, quiet string) *alertBook {
	return &alertBook{t: t, mode: mode, quiet: quiet, items: map[string]*alertItem{}, born: time.Now().Add(-time.Minute), hub: true,
		claimed: map[string]bool{}, saved: map[string]int{}, unsaved: map[string]bool{}}
}

// alertLock is the fake inbox's lock: it notes whether it is held.
type alertLock struct{ b *alertBook }

func (l alertLock) Lock()   { l.b.mu.Lock(); l.b.locked = true }
func (l alertLock) Unlock() { l.b.locked = false; l.b.mu.Unlock() }

func (b *alertBook) host() NeedsYouAlertHost[*alertItem] {
	under := func(what string, want bool) {
		if b.locked != want {
			b.t.Errorf("%s ran with the lock held: %v, want %v", what, b.locked, want)
		}
	}
	return NeedsYouAlertInbox(alertLock{b},
		func() map[string]*alertItem { under("Items", true); return b.items },
		func(it *alertItem) NeedsYouAlertItem {
			under("View", true)
			return NeedsYouAlertItem{id: it.id, last: it.last, source: it.source, kind: it.kind, connector: it.connector, mail: it.mail,
				inNeedsYou: it.inNeedsYou && !it.done, open: !it.done, conversationTakes: it.takes,
				read: it.read, excluded: it.excluded, autoAgent: it.autoAgent, ownerResponse: it.ownerResponse, senderExternal: it.senderExternal,
				updatedAt: it.updatedAt, title: it.title, sender: it.sender, preview: it.preview, summary: it.summary,
				mentions: it.reported(), newestKind: it.newestKind(), account: it.account, mark: &it.mark}
		}).
		Reads(time.Now, func() i18n.Lang { return i18n.En }, func(source string) string { return "source " + source }).
		Judges(func(it *alertItem, owner string) bool { under("Own", true); return it.own && owner == "owner" },
			func(it *alertItem) bool { under("Muted", true); return it.muted },
			func(it *alertItem, since time.Time) bool {
				under("OwnerActed", true)
				return ChainStepSince(it.chain, since, func(e alertEntry) ChainStep { return ChainStep{kind: e.kind, at: e.at} },
					"sent", "self_replied", "confirmed", "rejected", "instructed", "done", "reopened")
			}).
		Hides(func(time.Time) map[string]bool { under("Hidden", true); return b.hidden }).
		Notes(func(it *alertItem) { under("Note", true); it.noted++ }).
		Outside(func() string { under("Owner", false); return "owner" },
			func(items []*alertItem) {
				under("Save", false)
				for _, it := range items {
					b.saved[it.id]++
				}
			}).
		ByMessage(b.byMessage).
		Hub(b.hub,
			func(id string) (claimed, logged bool, err error) {
				under("Claim", false)
				switch {
				case b.logUnread:
					return false, false, errors.New("the notifications log could not be read")
				case b.claimedBefore:
					return false, false, nil
				case b.claimed[id]:
					return false, !b.unsaved[id], nil
				}
				b.claimed[id] = true
				return true, false, nil
			},
			func(_ string, n assistantwire.Notification) (outcome, hubSaid, delivery string, saved bool) {
				under("Push", false)
				outcome, hubSaid, delivery = b.push(n)
				if b.storeDown { // the record is written and no store takes it
					b.unsaved[n.ID] = true
				}
				return outcome, hubSaid, delivery, !b.unsaved[n.ID]
			})
}

// push is what the fake hub answers to one push, without what became of its record.
func (b *alertBook) push(n assistantwire.Notification) (outcome, hubSaid, delivery string) {
	if b.failNext > 0 {
		b.failNext--
		outcome, hubSaid = NeedsYouAlertPushOutcome(errors.New("the hub is away"), "", "")
		return outcome, cmp.Or(b.said, hubSaid), b.delivery
	}
	b.pushes = append(b.pushes, n) // a push the hub keeps back is one it took
	// The hub's own answer, read as the assistant reads it.
	if b.answer != nil {
		outcome, hubSaid, delivery, _ = NeedsYouAlertPushed(n, "", "", nil, false, *b.answer, b.missed)
		return outcome, hubSaid, delivery
	}
	if b.held != "" {
		outcome, hubSaid = NeedsYouAlertPushOutcome(nil, "held", b.held)
		return outcome, cmp.Or(b.said, hubSaid), b.delivery
	}
	outcome, hubSaid = NeedsYouAlertPushOutcome(nil, "", "")
	return outcome, cmp.Or(b.said, hubSaid), b.delivery
}

// pass runs one pass, as an inbox change starts one.
func (b *alertBook) pass() {
	RunNeedsYouAlerts(b.mode, ParseNeedsYouAlertQuietList(b.quiet), func() time.Time {
		if b.locked {
			b.t.Error("the period was asked for with the lock held")
		}
		b.sinceAsked++
		return b.born
	}, b.host())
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

// entries are the decisions the item's marker keeps, oldest first, as the entries a listing shows them as. The
// inbox was told of each one, and the item's own chain holds none.
func (b *alertBook) entries(id string) []alertEntry {
	b.t.Helper()
	it := b.items[id]
	var out []alertEntry
	if it.mark != nil {
		for _, d := range it.mark.state.Log {
			out = append(out, alertEntry{kind: NeedsYouAlertChain, at: d.At, text: d.Text, detail: d.Detail})
		}
	}
	if it.noted < len(out) {
		b.t.Errorf("%s: the inbox was told of %d decisions, the marker keeps %d", id, it.noted, len(out))
	}
	for _, e := range it.chain {
		if e.kind == NeedsYouAlertChain {
			b.t.Errorf("%s: a decision was written into the item's chain: %+v", id, e)
		}
	}
	return out
}

// alertNoKind is a fixture item's senderKind for a connector that confirmed no kind of the newest sender.
const alertNoKind = "none"

// newestKind is the kind the fixture's connector confirmed of whoever wrote the item's newest message. The tests
// that were written before the kinds say "a confirmed colleague" with senderExternal false and "not known" with nil,
// so here a connector that says the sender is not outside also confirms a colleague's kind, unless senderKind names
// what it confirmed. The alert itself never reads the word that way: a sender that is only said not to be outside
// has no kind (TestNeedsYouAlertPassDirectChatNeedsAConfirmedKind).
func (it *alertItem) newestKind() string {
	switch {
	case it.senderKind == alertNoKind:
		return ""
	case it.senderKind != "":
		return it.senderKind
	case it.senderExternal != nil && !*it.senderExternal:
		return needsYouSenderColleague
	}
	return ""
}

// The connector's word that a sender is not outside the organization confirms nobody. A Feishu direct chat whose
// newest sender has no kind stays quiet as not known, whatever that word says; one whose newest sender is a bot of
// the owner's organization stays quiet as a bot's, and a confirmed colleague's alerts. In another source's direct
// chat a bot's kind keeps it quiet too, and a sender without a kind rings as before.
func TestNeedsYouAlertPassDirectChatNeedsAConfirmedKind(t *testing.T) {
	b := newAlertBook(t, "on", "")
	kind := func(k string) func(*alertItem) { return func(it *alertItem) { it.senderKind = k } }
	b.put(
		alertChat("not-outside", "larkx", "dm", kind(alertNoKind)), // senderExternal false, no kind
		alertChat("same-org-bot", "larkx", "dm", kind(needsYouSenderBot)),
		alertChat("colleague", "larkx", "dm", kind(needsYouSenderColleague)),
		alertChat("bot-elsewhere", "chatx", "dm", kind(needsYouSenderBot)),
		alertChat("no-kind-elsewhere", "chatx", "dm", kind(alertNoKind)),
	)
	b.checkDecisions("100", map[string]alertWant{
		"not-outside":       {NeedsYouAlertSkipped, NeedsYouAlertSenderUnknown},
		"same-org-bot":      {NeedsYouAlertSkipped, NeedsYouAlertBot},
		"colleague":         {NeedsYouAlertSent, NeedsYouAlertDM},
		"bot-elsewhere":     {NeedsYouAlertSkipped, NeedsYouAlertBot},
		"no-kind-elsewhere": {NeedsYouAlertSent, NeedsYouAlertDM},
	})
	if len(b.pushes) != 2 {
		t.Fatalf("%d pushes, want one for the colleague and one for the other source's sender without a kind", len(b.pushes))
	}
}

// alertChat is a sorted "Needs you" item as a chat connector hands it over: the kind as the connector wrote it, and
// the sender's and the chat's ids in its tags ("sender-<id>", "chat-<id>"). A direct chat's sender is one the
// connector confirmed as a colleague, as a Feishu direct chat must be to alert; change says otherwise.
func alertChat(id, source, kind string, change func(*alertItem)) *alertItem {
	it := &alertItem{id: id, source: source, kind: kind, last: "100", inNeedsYou: true, updatedAt: time.Now(),
		title: "Example chat", sender: "Example Sender", preview: "hello",
		connector: &assistantwire.InboxConnector{Thread: "chat-" + id, Tags: []connectorwire.Tag{
			{Key: connectorwire.TagSender, Value: "sender-" + id}, {Key: connectorwire.TagChat, Value: "chat-" + id}}}}
	if kind == "dm" {
		it.senderExternal = alertBool(false)
	}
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
		rang             bool // the item-level rule takes the alert as one that rang: the next message stays quiet
		noRecord         bool // the log holds no saved record of the alert: the chain entry names none
		unconfirmed      bool // a record may exist and is not known to be saved: the chain entry says so
		wantPushes       int  // pushes the hub took for the first message
		wantPushesThen   int  // pushes the hub took once the next message was decided
	}{
		"sent": {outcome: NeedsYouAlertSent, reason: NeedsYouAlertDM, rang: true, wantPushes: 1, wantPushesThen: 1},
		"held by the hub": {
			prepare: func(b *alertBook) { b.held = "ln_p1" }, recover: func(b *alertBook) { b.held = "" },
			outcome: NeedsYouAlertHeld, reason: NeedsYouAlertDM, hubSaid: "ln_p1", wantPushes: 1, wantPushesThen: 2, // the hub took the held push too
		},
		"request failed": {
			prepare: func(b *alertBook) { b.failNext = 1 },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertDM, hubSaid: "request_failed", wantPushesThen: 1,
		},
		"no hub": { // nothing was asked for and nothing is in the log: no record is named
			prepare: func(b *alertBook) { b.hub = false }, recover: func(b *alertBook) { b.hub = true },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertDM, hubSaid: NeedsYouSaidNoHub, noRecord: true, wantPushesThen: 1,
		},
		"duplicate: the log holds the alert's record": {
			prepare: func(b *alertBook) { b.claimed[NeedsYouAlertID("dm", "100")] = true },
			outcome: NeedsYouAlertSkipped, reason: NeedsYouAlertDuplicate, wantPushesThen: 1,
		},
		"duplicate: claimed before, its record not written yet": {
			prepare: func(b *alertBook) { b.claimedBefore = true }, recover: func(b *alertBook) { b.claimedBefore = false },
			outcome: NeedsYouAlertSkipped, reason: NeedsYouAlertDuplicate, hubSaid: NeedsYouSaidClaimedBefore, noRecord: true, unconfirmed: true, wantPushesThen: 1,
		},
		"the push went and no store took its record": { // the outcome is the push's own; the chain names no record
			prepare: func(b *alertBook) { b.storeDown = true }, recover: func(b *alertBook) { b.storeDown = false },
			outcome: NeedsYouAlertSent, reason: NeedsYouAlertDM, rang: true, noRecord: true, unconfirmed: true, wantPushes: 1, wantPushesThen: 1,
		},
		"the log cannot be read": { // not a duplicate: nothing is pushed on a log that may hold the alert, no record is made up
			prepare: func(b *alertBook) { b.logUnread = true }, recover: func(b *alertBook) { b.logUnread = false },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertDM, hubSaid: NeedsYouSaidLogUnread, noRecord: true, wantPushesThen: 1,
		},
		// From here on the inbox says where the push went, as the assistant's does (NeedsYouAlertPushed).
		"a device took it": {
			prepare: func(b *alertBook) { b.delivery = NeedsYouDeliverySent },
			outcome: NeedsYouAlertSent, reason: NeedsYouAlertDM, rang: true, wantPushes: 1, wantPushesThen: 1,
		},
		"the hub did not say whether a device got it": { // not written down as sent; what keeps the next message quiet is unchanged
			prepare: func(b *alertBook) { b.answer = &assistantwire.NotifyResult{OK: true} },
			outcome: NeedsYouAlertUnknown, reason: NeedsYouAlertDM, hubSaid: NeedsYouSaidDevicesUnreported, rang: true, wantPushes: 1, wantPushesThen: 1,
		},
		"the hub no longer knows what became of it": {
			prepare: func(b *alertBook) { b.delivery, b.said = NeedsYouDeliveryUnknown, NeedsYouSaidUnknownAtHub },
			outcome: NeedsYouAlertUnknown, reason: NeedsYouAlertDM, hubSaid: NeedsYouSaidUnknownAtHub, rang: true, wantPushes: 1, wantPushesThen: 1,
		},
		"kept for the hub that is away": { // not written down as held back
			prepare: func(b *alertBook) { b.held, b.delivery = "hub_away", NeedsYouDeliveryQueued },
			recover: func(b *alertBook) { b.held, b.delivery = "", "" },
			outcome: NeedsYouAlertQueued, reason: NeedsYouAlertDM, hubSaid: "hub_away", wantPushes: 1, wantPushesThen: 2,
		},
		"kept by the hub for a device that is offline": {
			prepare: func(b *alertBook) { b.held, b.delivery = "kept", NeedsYouDeliveryQueued },
			recover: func(b *alertBook) { b.held, b.delivery = "", "" },
			outcome: NeedsYouAlertQueued, reason: NeedsYouAlertDM, hubSaid: "kept", wantPushes: 1, wantPushesThen: 2,
		},
		"held back by a rule of the hub's": {
			prepare: func(b *alertBook) { b.held, b.delivery = "ln_p1", NeedsYouDeliveryHeld },
			recover: func(b *alertBook) { b.held, b.delivery = "", "" },
			outcome: NeedsYouAlertHeld, reason: NeedsYouAlertDM, hubSaid: "ln_p1", wantPushes: 1, wantPushesThen: 2,
		},
		"no device takes it": {
			prepare: func(b *alertBook) { b.held, b.delivery = "no_device", NeedsYouDeliveryNotSent },
			recover: func(b *alertBook) { b.held, b.delivery = "", "" },
			outcome: NeedsYouAlertNotSent, reason: NeedsYouAlertDM, hubSaid: "no_device", wantPushes: 1, wantPushesThen: 2,
		},
		"the request was refused": {
			prepare: func(b *alertBook) { b.failNext, b.delivery, b.said = 1, NeedsYouDeliveryNotSent, NeedsYouSaidRefused },
			recover: func(b *alertBook) { b.delivery, b.said = "", "" },
			outcome: NeedsYouAlertFailed, reason: NeedsYouAlertDM, hubSaid: NeedsYouSaidRefused, wantPushesThen: 1,
		},
		"the request was never answered": { // it may have rung: not written down as failed
			prepare: alertUnanswered,
			recover: func(b *alertBook) { b.delivery, b.said = "", "" },
			outcome: NeedsYouAlertUnknown, reason: NeedsYouAlertDM, hubSaid: NeedsYouSaidUnanswered, wantPushesThen: 1,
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
			if c.rang == mark.AlertedAt().IsZero() {
				t.Fatalf("outcome %s with alerted_at %v: only an alert the item-level rule takes as rung starts the quiet time", c.outcome, mark.AlertedAt())
			}
			if len(b.pushes) != c.wantPushes {
				t.Fatalf("the hub took %d pushes for the first message, want %d: %+v", len(b.pushes), c.wantPushes, b.pushes)
			}
			wantDetail := alertWhy(c.reason)
			if c.hubSaid != "" {
				wantDetail += " · " + c.hubSaid
			}
			if !c.noRecord {
				wantDetail += " · " + wantID
			}
			if c.unconfirmed {
				wantDetail += " · " + alertRecordUnconfirmed
			}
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
			if c.rang {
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
// push kept back with the hub's word, one that is kept for later or whose fate is not known with the word for that,
// and only one the hub handed to a device with none.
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
		"kept for the hub":            {NeedsYouAlertHeld, nil, false, "hub_away", false, "hub_away", false, ""},
		"request failed":              {NeedsYouAlertFailed, errors.New("the hub is away"), false, "", false, "", true, "the hub is away"},
		// A push whose request went through and that is not known to be a device's says so, and is never a hold.
		"the hub no longer knows":         {NeedsYouAlertSent, nil, false, NeedsYouSaidUnknownAtHub, false, NeedsYouSaidUnknownAtHub, false, ""},
		"the hub named no devices":        {NeedsYouAlertSent, nil, true, NeedsYouSaidDevicesUnreported, false, NeedsYouSaidDevicesUnreported, false, ""},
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

// What was already in the inbox when the alert's period began never alerts: the first rollout does not ring for
// the backlog. It is written down as such. What arrived since is decided. (A draft made since does not make an old
// message a new one: the pass is not told a draft's time at all; the wiring test of the period checks it.)
func TestNeedsYouAlertPassSkipsWhatWaitedBeforeStart(t *testing.T) {
	b := newAlertBook(t, "record", "")
	b.born = time.Now().Add(time.Hour)
	b.put(
		alertChat("dm", "larkx", "dm", nil),
		alertChat("arrived-since", "larkx", "dm", func(it *alertItem) { it.updatedAt = time.Now().Add(2 * time.Hour) }),
	)
	b.checkDecisions("100", map[string]alertWant{
		"dm":            {NeedsYouAlertSkipped, NeedsYouAlertOld},
		"arrived-since": {NeedsYouAlertRecorded, NeedsYouAlertDM},
	})
}

// The do-not-alert list keeps a sender or a chat quiet by its id. It is the only thing that does for a bot of the
// owner's organization: larkx hands a bot's one-to-one chat over as a direct message like a person's, and the
// connector's word says where a sender belongs, not what it is, so such a bot that is not listed alerts (a known
// limit; record mode shows which chats to list). The senders below are ones the connector calls colleagues.
func TestNeedsYouAlertPassQuietList(t *testing.T) {
	b := newAlertBook(t, "record", "chat-bot, sender-ext")
	b.put(
		alertChat("bot", "larkx", "dm", nil),          // a bot's chat as larkx writes it; its chat is listed
		alertChat("ext", "larkx", "dm", nil),          // a sender the owner listed
		alertChat("unlisted-bot", "larkx", "dm", nil), // the bot's shape, not listed: alerts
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
		// Every decision is kept on its own, for the message it was made for: the alert's and the two quiet ones.
		log := b.items["dm"].mark.state.Log
		if entries := b.entries("dm"); len(entries) != 3 || len(log) != 3 {
			t.Fatalf("decisions %+v, want the alert and the two quiet ones", log)
		}
		for i, want := range []struct{ id, of, outcome, reason string }{
			{"a1", "100", NeedsYouAlertRecorded, NeedsYouAlertDM},
			{"a2", "101", NeedsYouAlertSkipped, NeedsYouAlertRecent},
			{"a3", "102", NeedsYouAlertSkipped, NeedsYouAlertRecent},
		} {
			if d := log[i]; d.ID != want.id || d.Of != want.of || d.Outcome != want.outcome || d.Reason != want.reason || d.At.IsZero() || d.Text == "" {
				t.Errorf("decision %d is %+v, want %+v with its time and copy", i, d, want)
			}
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
		if !b.items["dm"].mark.state.Handled {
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

// A direct chat stays quiet when the connector identifies the sender as external, and the chain says why. In a
// Feishu direct chat a sender the connector says nothing of stays quiet too, with a reason of its own: it is not
// taken for a colleague, is not called external, and starts no quiet time. Only a sender the connector confirmed as
// a colleague alerts there. In a direct chat of another source an unknown sender remains eligible and rings as it
// did before the field. A kind the scope already keeps quiet keeps its own reason.
// Group mentions are not judged by this word: TestNeedsYouAlertPassGroupMentionIsNotJudgedByTheLastSpeaker.
func TestNeedsYouAlertPassDirectChatStaysQuietForAnExternalSender(t *testing.T) {
	b := newAlertBook(t, "on", "")
	notKnown := func(it *alertItem) { it.senderExternal = nil }
	b.put(
		alertChat("outside", "larkx", "dm", func(it *alertItem) { it.senderExternal = alertBool(true) }),
		alertChat("colleague", "larkx", "dm", func(it *alertItem) { it.senderExternal = alertBool(false) }),
		alertChat("unknown", "larkx", "dm", notKnown),
		alertChat("unknown-builtin", "larkcli", "dm", notKnown),
		alertChat("unknown-elsewhere", "chatx", "dm", notKnown),
		alertChat("named-bot", "larkcli", "bot", func(it *alertItem) { it.senderExternal = alertBool(true) }),
		alertChat("colleague-bot", "larkx", "bot", func(it *alertItem) { it.senderExternal = alertBool(false) }),
	)
	b.checkDecisions("100", map[string]alertWant{
		"outside":           {NeedsYouAlertSkipped, NeedsYouAlertExternal},
		"colleague":         {NeedsYouAlertSent, NeedsYouAlertDM},
		"unknown":           {NeedsYouAlertSkipped, NeedsYouAlertSenderUnknown},
		"unknown-builtin":   {NeedsYouAlertSkipped, NeedsYouAlertSenderUnknown},
		"unknown-elsewhere": {NeedsYouAlertSent, NeedsYouAlertDM},
		"named-bot":         {NeedsYouAlertSkipped, NeedsYouAlertBot},
		"colleague-bot":     {NeedsYouAlertSkipped, NeedsYouAlertBot},
	})
	if entries := b.entries("outside"); len(entries) != 1 || entries[0].detail != alertWhy(NeedsYouAlertExternal) {
		t.Errorf("outside: chain entries %+v, want one saying the sender is outside the organization", entries)
	}
	if entries := b.entries("unknown"); len(entries) != 1 || entries[0].detail != alertWhy(NeedsYouAlertSenderUnknown) ||
		entries[0].detail == alertWhy(NeedsYouAlertExternal) {
		t.Errorf("unknown: chain entries %+v, want one saying the sender is not confirmed as a colleague", entries)
	}
	if mark := b.decided("unknown", "100"); mark.NotificationID() != "" || !mark.AlertedAt().IsZero() {
		t.Errorf("unknown: marker %+v, want no notification and no quiet time started", mark)
	}
	if len(b.pushes) != 2 {
		t.Fatalf("pushed %+v, want the confirmed colleague and the other source's sender not known", b.pushes)
	}

	// No quiet time was started: once the connector confirms the sender, the next message alerts at once. A message
	// after that which comes without the word is quiet for the alert before it, and one that comes without the word
	// after the owner dealt with the item is quiet for the sender again.
	b.items["unknown"].senderExternal = alertBool(false)
	b.next("unknown", "101")
	if mark := b.decided("unknown", "101"); mark.Outcome() != NeedsYouAlertSent || mark.Reason() != NeedsYouAlertDM || len(b.pushes) != 3 {
		t.Fatalf("the sender confirmed on the next message: %s/%s with %d pushes, want sent/dm and a third push", mark.Outcome(), mark.Reason(), len(b.pushes))
	}
	b.items["unknown"].senderExternal = nil
	b.next("unknown", "102")
	if mark := b.decided("unknown", "102"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertRecent {
		t.Errorf("a message without the word inside the quiet time: %s/%s, want skipped/recent", mark.Outcome(), mark.Reason())
	}
	b.items["unknown"].chain = append(b.items["unknown"].chain, alertEntry{kind: "sent", at: time.Now()})
	b.next("unknown", "103")
	if mark := b.decided("unknown", "103"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertSenderUnknown || len(b.pushes) != 3 {
		t.Errorf("a message without the word after the owner answered: %s/%s with %d pushes, want skipped/sender_unknown and no push",
			mark.Outcome(), mark.Reason(), len(b.pushes))
	}
}

// Record mode writes the same down and alerts nobody: a Feishu direct chat whose sender is not known is not one that
// would have alerted.
func TestNeedsYouAlertPassDirectChatSenderNotKnownInRecordMode(t *testing.T) {
	b := newAlertBook(t, "record", "")
	b.put(
		alertChat("colleague", "larkx", "dm", nil),
		alertChat("unknown", "larkx", "dm", func(it *alertItem) { it.senderExternal = nil }),
	)
	b.checkDecisions("100", map[string]alertWant{
		"colleague": {NeedsYouAlertRecorded, NeedsYouAlertDM},
		"unknown":   {NeedsYouAlertSkipped, NeedsYouAlertSenderUnknown},
	})
	if len(b.pushes) != 0 {
		t.Fatalf("record mode pushed %+v", b.pushes)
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
		it.ownerResponse = alertReply("101")
	}
	b.put(
		alertChat("concluded", "larkx", "mention", func(it *alertItem) { it.inNeedsYou, it.takes = false, true }),
		alertChat("answered", "larkx", "dm", alerted),
		alertChat("promised", "larkx", "dm", alerted),
	)
	if mark := b.decided("concluded", "100"); mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertOld {
		t.Fatalf("concluded: decided %s/%s, want skipped/old", mark.Outcome(), mark.Reason())
	}

	// The reply each item holds is judged: one is filed on it, the other stays in "Needs you".
	b.items["answered"].done = true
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

// NeedsYouAlertOf and its steps put each value in its own field. Every step is checked alone against an item that
// differs in that field only, so a value that landed in another field of its kind shows; then all of them together,
// in two orders.
func TestNeedsYouAlertOfPutsEachValueInItsField(t *testing.T) {
	lark, group, conn := &assistantwire.InboxLark{}, &assistantwire.InboxGroup{}, &assistantwire.InboxConnector{}
	response, external := &connectorwire.OwnerResponse{}, new(bool)
	var slot *NeedsYouAlertMark
	arrived := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	updated := arrived.Add(time.Minute)
	base := NeedsYouAlertOf("id", &slot)
	with := func(change func(*NeedsYouAlertItem)) NeedsYouAlertItem {
		v := NeedsYouAlertItem{id: "id", mark: &slot}
		change(&v)
		return v
	}
	if base != with(func(*NeedsYouAlertItem) {}) {
		t.Fatalf("NeedsYouAlertOf = %+v, want the id and the marker's place and nothing else", base)
	}
	for name, c := range map[string]struct{ got, want NeedsYouAlertItem }{
		"Blocks":            {base.Blocks(lark, group, conn), with(func(v *NeedsYouAlertItem) { v.lark, v.group, v.connector = lark, group, conn })},
		"Newest":            {base.Newest("last"), with(func(v *NeedsYouAlertItem) { v.last = "last" })},
		"From":              {base.From("source"), with(func(v *NeedsYouAlertItem) { v.source = "source" })},
		"ReadBy":            {base.ReadBy("account"), with(func(v *NeedsYouAlertItem) { v.account = "account" })},
		"OfKind":            {base.OfKind("kind"), with(func(v *NeedsYouAlertItem) { v.kind = "kind" })},
		"HasMail":           {base.HasMail(true), with(func(v *NeedsYouAlertItem) { v.mail = true })},
		"HasOtherBlock":     {base.HasOtherBlock(true), with(func(v *NeedsYouAlertItem) { v.otherBlock = true })},
		"InNeedsYou":        {base.InNeedsYou(true), with(func(v *NeedsYouAlertItem) { v.inNeedsYou = true })},
		"Open":              {base.Open(true), with(func(v *NeedsYouAlertItem) { v.open = true })},
		"ConversationTakes": {base.ConversationTakes(true), with(func(v *NeedsYouAlertItem) { v.conversationTakes = true })},
		"Read":              {base.Read(true), with(func(v *NeedsYouAlertItem) { v.read = true })},
		"Excluded":          {base.Excluded(true), with(func(v *NeedsYouAlertItem) { v.excluded = true })},
		"AutoAgent":         {base.AutoAgent(true), with(func(v *NeedsYouAlertItem) { v.autoAgent = true })},
		"Answered":          {base.Answered(response), with(func(v *NeedsYouAlertItem) { v.ownerResponse = response })},
		"SenderExternal":    {base.SenderExternal(external), with(func(v *NeedsYouAlertItem) { v.senderExternal = external })},
		"Arrived":           {base.Arrived(arrived), with(func(v *NeedsYouAlertItem) { v.arrivedAt = arrived })},
		"Updated":           {base.Updated(updated), with(func(v *NeedsYouAlertItem) { v.updatedAt = updated })},
		"Titled":            {base.Titled("title"), with(func(v *NeedsYouAlertItem) { v.title = "title" })},
		"SentBy":            {base.SentBy("sender"), with(func(v *NeedsYouAlertItem) { v.sender = "sender" })},
		"Previewed":         {base.Previewed("preview"), with(func(v *NeedsYouAlertItem) { v.preview = "preview" })},
		"Summarized":        {base.Summarized("summary"), with(func(v *NeedsYouAlertItem) { v.summary = "summary" })},
		"a yes taken back":  {base.Read(true).Read(false), base},
	} {
		if c.got != c.want {
			t.Errorf("%s: %+v, want %+v", name, c.got, c.want)
		}
	}
	want := NeedsYouAlertItem{id: "id", last: "last", source: "source", account: "account", kind: "kind", lark: lark, group: group, connector: conn,
		mail: true, otherBlock: true, inNeedsYou: true, open: true, conversationTakes: true, read: true, excluded: true, autoAgent: true,
		ownerResponse: response, senderExternal: external, arrivedAt: arrived, updatedAt: updated,
		title: "title", sender: "sender", preview: "preview", summary: "summary", mark: &slot}
	for name, got := range map[string]NeedsYouAlertItem{
		"in the order the inbox uses": base.Blocks(lark, group, conn).Newest("last").From("source").ReadBy("account").OfKind("kind").HasMail(true).HasOtherBlock(true).
			InNeedsYou(true).Open(true).ConversationTakes(true).Read(true).Excluded(true).AutoAgent(true).
			Answered(response).SenderExternal(external).Arrived(arrived).Updated(updated).
			Titled("title").SentBy("sender").Previewed("preview").Summarized("summary"),
		"in another order": base.Summarized("summary").Previewed("preview").SentBy("sender").Titled("title").
			Updated(updated).Arrived(arrived).SenderExternal(external).Answered(response).
			AutoAgent(true).Excluded(true).Read(true).ConversationTakes(true).Open(true).InNeedsYou(true).
			HasOtherBlock(true).HasMail(true).OfKind("kind").ReadBy("account").From("source").Newest("last").Blocks(lark, group, conn),
	} {
		if got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
}

// The host's groups keep each function they are given in its own place: every one says its name when called, and
// the host calls them by the names a pass uses. The lock is the one handed over, and Hub keeps its yes or no.
func TestNeedsYouAlertHostGroupsKeepWhatTheyAreGiven(t *testing.T) {
	var called []string
	say := func(name string) { called = append(called, name) }
	var mu sync.Mutex
	h := NeedsYouAlertInbox(&mu,
		func() map[string]string { say("items"); return nil },
		func(string) NeedsYouAlertItem { say("view"); return NeedsYouAlertItem{} }).
		Reads(func() time.Time { say("now"); return time.Time{} }, func() i18n.Lang { say("lang"); return i18n.En },
			func(string) string { say("sourceName"); return "" }).
		Judges(func(string, string) bool { say("own"); return false }, func(string) bool { say("muted"); return false },
			func(string, time.Time) bool { say("ownerActed"); return false }).
		Hides(func(time.Time) map[string]bool { say("hidden"); return nil }).
		Notes(func(string) { say("note") }).
		Outside(func() string { say("owner"); return "" }, func([]string) { say("save") }).
		Hub(true, func(string) (bool, bool, error) { say("claim"); return false, false, nil },
			func(string, assistantwire.Notification) (string, string, string, bool) {
				say("push")
				return "", "", "", true
			}).
		ByMessage(NeedsYouAlertModeRecord)
	h.items()
	h.view("")
	h.now()
	h.lang()
	h.sourceName("")
	h.own("", "")
	h.muted("")
	h.ownerActed("", time.Time{})
	h.hidden(time.Time{})
	h.note("")
	h.owner()
	h.save(nil)
	h.claim("")
	h.push("", assistantwire.Notification{})
	if got, want := strings.Join(called, " "), "items view now lang sourceName own muted ownerActed hidden note owner save claim push"; got != want {
		t.Errorf("the host called %q, want %q", got, want)
	}
	if h.lock != sync.Locker(&mu) || !h.hub || h.byMessage != NeedsYouAlertModeRecord {
		t.Errorf("the host's lock is %v, hub %v and by-message mode %q, want the lock handed over, a hub and the mode it was given", h.lock, h.hub, h.byMessage)
	}
	if NeedsYouAlertInbox[string](&mu, nil, nil).Hub(false, nil, nil).hub {
		t.Error("a host told it has no hub says it has one")
	}
}
