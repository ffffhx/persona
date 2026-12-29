//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// newAlertService is a Service with an empty, read inbox whose needs-you alert runs in mode, with quiet as the
// owner's do-not-alert list.
func newAlertService(t *testing.T, mode, quiet string) (*Service, *fakeHub) {
	t.Helper()
	t.Setenv(inboxNeedsYouAlertEnv, mode)
	t.Setenv(inboxNeedsYouAlertQuietEnv, quiet)
	f := newFakeHub().withMachine()
	f.inbox = newFakeInbox()
	st := newInboxMemStore()
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	s.inbox.init()
	waitNeedsYouIdle(t, s)
	if err := s.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inboxNeedsYouAlertPasses.Wait) // a pass saves and logs: none outlives its test
	return s, f
}

// alertChatItem is a sorted "Needs you" item as a chat connector hands it over: no Lark block, the kind as the
// connector wrote it, and the sender's and the chat's ids in its tags ("sender-<id>", "chat-<id>").
func alertChatItem(id, source, kind string, change func(*InboxItem)) *InboxItem {
	now := time.Now()
	it := &InboxItem{ID: id, Source: source, Kind: kind, Title: "Example chat", Sender: "Example Sender", Preview: "hello",
		Count: 1, StartedAt: now, UpdatedAt: now, Tier: TierAction, Last: "100", TriagedAt: "100",
		Connector: &InboxConnector{Thread: "chat-" + id, Tags: []connectorwire.Tag{
			{Key: connectorwire.TagSender, Value: "sender-" + id}, {Key: connectorwire.TagChat, Value: "chat-" + id}}}}
	if change != nil {
		change(it)
	}
	return it
}

// alertPut puts items into the inbox and saves them, as a collection that brought them in does.
func alertPut(s *Service, items ...*InboxItem) {
	s.inbox.mu.Lock()
	for _, it := range items {
		s.inbox.items[it.ID] = it
	}
	s.inbox.mu.Unlock()
	s.saveInbox(context.Background(), items)
}

// alertNextMessage moves the item to a new, sorted, unread newest message and saves it.
func alertNextMessage(s *Service, id, last string) {
	s.inbox.mu.Lock()
	it := s.inbox.items[id]
	it.Last, it.TriagedAt, it.Read, it.Count = last, last, false, it.Count+1
	s.inbox.mu.Unlock()
	s.saveInbox(context.Background(), []*InboxItem{it})
}

// waitAlertMarker waits for the settled decision made for the item's messages up to of, and returns it.
func waitAlertMarker(t *testing.T, s *Service, id, of string) inboxNeedsYouAlert {
	t.Helper()
	var got inboxNeedsYouAlert
	waitFor(t, "the alert decision for "+id+" at "+of, func() bool {
		s.inbox.mu.Lock()
		defer s.inbox.mu.Unlock()
		it := s.inbox.items[id]
		if it == nil || it.NeedsYouAlert == nil || it.NeedsYouAlert.Of != of || it.NeedsYouAlert.Outcome == inboxcontext.NeedsYouAlertPending {
			return false
		}
		got = *it.NeedsYouAlert
		return true
	})
	inboxNeedsYouAlertPasses.Wait() // and for its chain entry and save
	return got
}

// alertEntries are the item's alert chain entries, oldest first.
func alertEntries(s *Service, id string) []InboxChainEntry {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	var out []InboxChainEntry
	if it := s.inbox.items[id]; it != nil {
		for _, e := range it.Chain {
			if e.Kind == ChainAlert {
				out = append(out, e)
			}
		}
	}
	return out
}

// alertPushes are the needs-you alerts the hub was asked to push.
func alertPushes(f *fakeHub) []Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Notification
	for _, n := range f.pushes {
		if strings.HasPrefix(n.ID, "inbox-needs-you-") {
			out = append(out, n)
		}
	}
	return out
}

// alertRecords are the notifications log's records of needs-you alerts.
func alertRecords(s *Service) []assistantwire.NotificationRecord {
	s.notifs.mu.Lock()
	defer s.notifs.mu.Unlock()
	var out []assistantwire.NotificationRecord
	for _, rec := range s.notifs.items {
		if rec.Source == inboxNeedsYouAlertSource {
			out = append(out, rec)
		}
	}
	return out
}

// alertWhy is the chain detail's first part for reason, in the inbox's language: why the item alerted or stayed quiet.
func alertWhy(s *Service, reason string) string {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	_, detail := inboxcontext.NeedsYouAlertChainCopy(s.inbox.userLang(), inboxcontext.NeedsYouAlertSkipped, reason, "", "")
	return detail
}

// When the alert is on, an item that enters "Needs you" in scope is pushed once through the assistant's push entry:
// a decision-class P0 with its own id as the related key, opening the item where the path is one the hub takes. The
// marker and the chain keep the decision's reason (direct chat, mention) whatever the hub did with the push, the
// chain names the notification, and the notifications log holds a record under the same id.
func TestNeedsYouAlertPushes(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	alertPut(s,
		alertChatItem("dm", "larkx", "dm", nil),
		alertChatItem("mention", "larkx", "mention", nil),
		alertChatItem("group", "larkx", "group", nil),
	)
	for id, reason := range map[string]string{"dm": inboxcontext.NeedsYouAlertDM, "mention": inboxcontext.NeedsYouAlertMention} {
		mark := waitAlertMarker(t, s, id, "100")
		wantID := inboxcontext.NeedsYouAlertID(id, "100")
		if mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != reason || mark.NotificationID != wantID || mark.AlertedAt.IsZero() {
			t.Errorf("%s: marker %+v, want sent/%s with notification %s", id, mark, reason, wantID)
		}
		entries := alertEntries(s, id)
		if len(entries) != 1 || entries[0].Detail != alertWhy(s, reason)+" · "+wantID {
			t.Errorf("%s: chain entries %+v, want one saying %q and naming %s", id, entries, alertWhy(s, reason), wantID)
		}
	}
	if mark := waitAlertMarker(t, s, "group", "100"); mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.NotificationID != "" {
		t.Errorf("group: marker %+v, want skipped without a notification", mark)
	}
	pushes := alertPushes(f)
	if len(pushes) != 2 {
		t.Fatalf("pushed %+v, want the direct chat and the mention", pushes)
	}
	for _, n := range pushes {
		if n.Kind != NotifyPush || n.GateClass != assistantwire.PushGateDecision || n.Level != assistantwire.LevelP0 ||
			n.RelatedKey != n.ID || n.Title == "" || !strings.Contains(n.Body, "hello") {
			t.Errorf("push %+v: want a decision-class P0 keyed by its own id, with the chat's name and the preview", n)
		}
		if n.Link != "" && !assistantwire.PushLinkOK(n.Link) {
			t.Errorf("push %s carries a link the hub refuses: %q", n.ID, n.Link)
		}
	}
	recs := alertRecords(s)
	if len(recs) != 2 {
		t.Fatalf("notification records %+v, want one for each push", recs)
	}
	// Each record names its item, and its id is the one the item's chain entry names: either is found from the other.
	for _, rec := range recs {
		item := string(rec.InboxItemID)
		if (item != "dm" && item != "mention") || string(rec.ID) != inboxcontext.NeedsYouAlertID(item, "100") {
			t.Errorf("record %+v: want the item's id and the alert's id for it", rec)
		}
		if entries := alertEntries(s, item); len(entries) != 1 || !strings.HasSuffix(entries[0].Detail, " · "+string(rec.ID)) {
			t.Errorf("record %s: the chain of %s does not name it: %+v", rec.ID, item, entries)
		}
	}
	// A later write under the same id that names no item (a hold's own record) keeps the item.
	s.recordNotification(context.Background(), notificationEntry{id: inboxcontext.NeedsYouAlertID("dm", "100"),
		kind: assistantwire.NotificationKindNotifyUser, source: inboxNeedsYouAlertSource, title: "again"})
	kept := false
	for _, rec := range alertRecords(s) {
		kept = kept || (string(rec.ID) == inboxcontext.NeedsYouAlertID("dm", "100") && rec.InboxItemID == "dm")
	}
	if !kept {
		t.Fatalf("a rewrite of the record lost its item: %+v", alertRecords(s))
	}

	// The same messages saved again push nothing more.
	s.inbox.mu.Lock()
	dm := s.inbox.items["dm"]
	dm.Title = "Example chat, renamed"
	s.inbox.mu.Unlock()
	s.saveInbox(context.Background(), []*InboxItem{dm})
	inboxNeedsYouAlertPasses.Wait()
	if again := alertPushes(f); len(again) != 2 {
		t.Fatalf("the same messages pushed again: %+v", again)
	}
	// Further messages inside the quiet time push nothing either; the chain says the item alerted moments ago.
	alertNextMessage(s, "dm", "101")
	if mark := waitAlertMarker(t, s, "dm", "101"); mark.Reason != inboxcontext.NeedsYouAlertRecent {
		t.Fatalf("the next message decided %s/%s, want skipped/recent", mark.Outcome, mark.Reason)
	}
	if again := alertPushes(f); len(again) != 2 {
		t.Fatalf("a message inside the quiet time pushed: %+v", again)
	}
}

// A push the hub holds back, a request that fails and an alert the log already holds are each written down as what
// they are, with the decision's reason kept (only a duplicate replaces it). None of them rang, so none keeps the
// item's next message quiet: that one alerts.
func TestNeedsYouAlertOutcomes(t *testing.T) {
	type outcome struct {
		prepare        func(s *Service, f *fakeHub)
		recover        func(f *fakeHub)
		outcome        string
		reason         string
		hubSaid        string
		record         bool // the notifications log holds this alert's record
		held, failed   bool
		wantPushesThen int // pushes the hub took once the next message alerted
	}
	for name, c := range map[string]outcome{
		"sent": {
			prepare: func(*Service, *fakeHub) {}, outcome: inboxcontext.NeedsYouAlertSent, reason: inboxcontext.NeedsYouAlertDM,
			record: true, wantPushesThen: 1,
		},
		"held by the hub": {
			prepare: func(_ *Service, f *fakeHub) {
				f.mu.Lock()
				f.notifyResult = NotifyResult{Held: true, Reason: "ln_p1"}
				f.mu.Unlock()
			},
			recover: func(f *fakeHub) {
				f.mu.Lock()
				f.notifyResult = NotifyResult{}
				f.mu.Unlock()
			},
			outcome: inboxcontext.NeedsYouAlertHeld, reason: inboxcontext.NeedsYouAlertDM, hubSaid: "ln_p1",
			record: true, held: true, wantPushesThen: 2, // the fake hub lists a held push too
		},
		"request failed": {
			prepare: func(_ *Service, f *fakeHub) {
				f.mu.Lock()
				f.failNotify = 1
				f.mu.Unlock()
			},
			outcome: inboxcontext.NeedsYouAlertFailed, reason: inboxcontext.NeedsYouAlertDM, hubSaid: "request_failed",
			record: true, failed: true, wantPushesThen: 1,
		},
		"duplicate": {
			prepare: func(s *Service, _ *fakeHub) {
				s.notifyLog().ClaimOnce(context.Background(), inboxcontext.NeedsYouAlertID("dm", "100"))
			},
			outcome: inboxcontext.NeedsYouAlertSkipped, reason: inboxcontext.NeedsYouAlertDuplicate, wantPushesThen: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newAlertService(t, "on", "")
			c.prepare(s, f)
			alertPut(s, alertChatItem("dm", "larkx", "dm", nil))
			mark := waitAlertMarker(t, s, "dm", "100")
			wantID := inboxcontext.NeedsYouAlertID("dm", "100")
			if mark.Outcome != c.outcome || mark.Reason != c.reason || mark.NotificationID != wantID {
				t.Fatalf("marker %+v, want %s/%s with notification %s", mark, c.outcome, c.reason, wantID)
			}
			if (c.outcome == inboxcontext.NeedsYouAlertSent) == mark.AlertedAt.IsZero() {
				t.Fatalf("outcome %s with alerted_at %v: only an alert that rang starts the quiet time", c.outcome, mark.AlertedAt)
			}
			wantDetail := alertWhy(s, c.reason)
			if c.hubSaid != "" {
				wantDetail += " · " + c.hubSaid
			}
			wantDetail += " · " + wantID
			entries := alertEntries(s, "dm")
			if len(entries) != 1 || entries[0].Detail != wantDetail {
				t.Fatalf("chain entries %+v, want one with detail %q", entries, wantDetail)
			}
			s.inbox.mu.Lock()
			wantText, _ := inboxcontext.NeedsYouAlertChainCopy(s.inbox.userLang(), c.outcome, c.reason, "", "")
			s.inbox.mu.Unlock()
			if entries[0].Text != wantText {
				t.Fatalf("chain text %q, want %q", entries[0].Text, wantText)
			}
			recs := alertRecords(s)
			if c.record != (len(recs) == 1) {
				t.Fatalf("notification records %+v, want a record: %v", recs, c.record)
			}
			if c.record {
				if string(recs[0].ID) != wantID || recs[0].InboxItemID != "dm" || recs[0].Held != c.held || recs[0].DeliveryFailed != c.failed ||
					(c.held && recs[0].HeldReason != c.hubSaid) {
					t.Fatalf("notification record %+v, want id %s held %v failed %v", recs[0], wantID, c.held, c.failed)
				}
			}

			// The next message: quiet after an alert that rang, alerted after one that did not.
			if c.recover != nil {
				c.recover(f)
			}
			alertNextMessage(s, "dm", "101")
			next := waitAlertMarker(t, s, "dm", "101")
			if c.outcome == inboxcontext.NeedsYouAlertSent {
				if next.Outcome != inboxcontext.NeedsYouAlertSkipped || next.Reason != inboxcontext.NeedsYouAlertRecent {
					t.Fatalf("after an alert that rang, the next message decided %s/%s, want skipped/recent", next.Outcome, next.Reason)
				}
			} else if next.Outcome != inboxcontext.NeedsYouAlertSent || next.Reason != inboxcontext.NeedsYouAlertDM {
				t.Fatalf("after an alert that did not ring (%s), the next message decided %s/%s, want sent/dm", name, next.Outcome, next.Reason)
			}
			if pushes := alertPushes(f); len(pushes) != c.wantPushesThen {
				t.Fatalf("the hub took %d pushes in all, want %d: %+v", len(pushes), c.wantPushesThen, pushes)
			}
		})
	}
}

// The alert opens its item: the push carries the item's page as its link, for an id with a colon too (a connector
// item's "<source>:<hex>"), and never a link the hub would drop.
func TestNeedsYouAlertOpensTheItem(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	alertPut(s, alertChatItem("larkx:0123456789abcdef", "larkx", "dm", nil))
	waitAlertMarker(t, s, "larkx:0123456789abcdef", "100")
	pushes := alertPushes(f)
	if len(pushes) != 1 || pushes[0].Link != "/inbox/larkx:0123456789abcdef" || !assistantwire.PushLinkOK(pushes[0].Link) {
		t.Fatalf("pushes %+v, want one that opens /inbox/larkx:0123456789abcdef", pushes)
	}
	for link, want := range map[string]bool{
		"/inbox/larkx:0123456789abcdef": true, "/reviews/2026-W49": true,
		"inbox/x": false, "//example.com/x": false, "/inbox/a b": false, "/inbox/a?b=c": false, "/inbox/a%3Ab": false, "/inbox/../x": false,
	} {
		if got := assistantwire.PushLinkOK(link); got != want {
			t.Errorf("PushLinkOK(%q) = %v, want %v", link, got, want)
		}
	}
}

// Inside the owner's quiet hours the alert names no level, so the rules every other push follows there decide;
// outside them it is P0 (TestNeedsYouAlertPushes).
func TestNeedsYouAlertLevelInQuietHours(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { v.TodosV2QuietHours = "00:00-23:59"; return nil }); err != nil {
		t.Fatal(err)
	}
	alertPut(s, alertChatItem("dm", "larkx", "dm", nil))
	waitAlertMarker(t, s, "dm", "100")
	pushes := alertPushes(f)
	if len(pushes) != 1 || pushes[0].Level == assistantwire.LevelP0 {
		t.Fatalf("pushes %+v, want one that is not P0 inside quiet hours", pushes)
	}
}

// In record mode every item that enters "Needs you" gets its decision and the reason on its chain, once, and no
// device is alerted: a person's direct chat and a personal mention would have alerted, the rest says why not.
func TestNeedsYouAlertRecordsDecisions(t *testing.T) {
	s, f := newAlertService(t, "record", "")
	mail := mailItem("mail", "shop@example.com", "Shop")
	mail.Tier = TierAction
	alertPut(s,
		alertChatItem("dm", "larkx", "dm", nil),
		alertChatItem("mention", "larkx", "mention", nil),
		alertChatItem("group", "larkx", "group", nil),
		alertChatItem("other-mention", "larkcli", "mention", nil),
		alertChatItem("read", "larkx", "dm", func(it *InboxItem) { it.Read = true }),
		alertChatItem("own", "larkx", "dm", func(it *InboxItem) {
			it.Connector.Tags = append(it.Connector.Tags, connectorwire.Tag{Key: "self", Value: "true"})
		}),
		alertChatItem("excluded", "larkx", "dm", func(it *InboxItem) { it.VisibilityExcluded = true }),
		alertChatItem("auto-agent", "larkx", "dm", func(it *InboxItem) {
			it.Agent = &InboxAgent{AutoAgentNotify: &inboxAutoAgentNotify{}}
		}),
		mail,
	)
	for id, want := range map[string]struct{ outcome, reason string }{
		"dm":            {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertDM},
		"mention":       {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention},
		"group":         {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertGroupNoMention},
		"other-mention": {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertMentionUnverified},
		"read":          {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertRead},
		"own":           {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertOwn},
		"excluded":      {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertExcluded},
		"auto-agent":    {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertAutoAgent},
		"mail":          {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertMail},
	} {
		of := "100"
		if id == "mail" {
			of = "-"
		}
		mark := waitAlertMarker(t, s, id, of)
		if mark.Outcome != want.outcome || mark.Reason != want.reason {
			t.Errorf("%s: decided %s/%s, want %s/%s", id, mark.Outcome, mark.Reason, want.outcome, want.reason)
		}
		if (mark.Outcome == inboxcontext.NeedsYouAlertRecorded) == mark.AlertedAt.IsZero() {
			t.Errorf("%s: outcome %s with alerted_at %v", id, mark.Outcome, mark.AlertedAt)
		}
		entries := alertEntries(s, id)
		if len(entries) != 1 || entries[0].Text == "" || entries[0].Detail == "" || entries[0].Via != ViaAssistant {
			t.Errorf("%s: chain entries %+v, want one with text and reason", id, entries)
		}
	}
	if pushes := alertPushes(f); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}

	// Another save of the same messages decides nothing again.
	s.inbox.mu.Lock()
	dm := s.inbox.items["dm"]
	dm.Title = "Example chat, renamed"
	s.inbox.mu.Unlock()
	s.saveInbox(context.Background(), []*InboxItem{dm})
	inboxNeedsYouAlertPasses.Wait()
	if entries := alertEntries(s, "dm"); len(entries) != 1 {
		t.Fatalf("the same messages were decided again: %+v", entries)
	}
	// The marker is the inbox's bookkeeping: the list never carries it.
	s.inbox.mu.Lock()
	listed := dm.listed()
	s.inbox.mu.Unlock()
	if listed.NeedsYouAlert != nil {
		t.Fatal("the marker is listed")
	}
}

// Off (the default) decides nothing and writes nothing.
func TestNeedsYouAlertOffByDefault(t *testing.T) {
	s, f := newAlertService(t, "", "")
	alertPut(s, alertChatItem("dm", "larkx", "dm", nil))
	inboxNeedsYouAlertPasses.Wait()
	s.inbox.mu.Lock()
	mark := s.inbox.items["dm"].NeedsYouAlert
	s.inbox.mu.Unlock()
	if mark != nil || len(alertEntries(s, "dm")) != 0 || len(alertPushes(f)) != 0 {
		t.Fatalf("off decided %+v, wrote %+v, pushed %+v", mark, alertEntries(s, "dm"), alertPushes(f))
	}
}

// What was already in "Needs you" when the process started never alerts: a restart or the first rollout does not
// ring for the backlog. It is written down as such.
func TestNeedsYouAlertSkipsWhatWaitedBeforeStart(t *testing.T) {
	s, _ := newAlertService(t, "record", "")
	s.born = time.Now().Add(time.Hour)
	alertPut(s, alertChatItem("dm", "larkx", "dm", nil))
	if mark := waitAlertMarker(t, s, "dm", "100"); mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.Reason != inboxcontext.NeedsYouAlertOld {
		t.Fatalf("decided %s/%s, want skipped/old", mark.Outcome, mark.Reason)
	}
}

// The do-not-alert list keeps a sender or a chat quiet by its id. It is the only thing that does for an external
// contact or a bot: larkx hands a bot's one-to-one chat over as a direct message like a person's, so a bot or an
// external contact that is not listed alerts (a known limit; record mode shows which chats to list).
func TestNeedsYouAlertQuietList(t *testing.T) {
	s, _ := newAlertService(t, "record", "chat-bot, sender-ext")
	alertPut(s,
		alertChatItem("bot", "larkx", "dm", nil),          // a bot's chat as larkx writes it; its chat is listed
		alertChatItem("ext", "larkx", "dm", nil),          // an external contact; the sender is listed
		alertChatItem("unlisted-bot", "larkx", "dm", nil), // the same shape, not listed: alerts
	)
	for id, want := range map[string]struct{ outcome, reason string }{
		"bot":          {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertListed},
		"ext":          {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertListed},
		"unlisted-bot": {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertDM},
	} {
		if mark := waitAlertMarker(t, s, id, "100"); mark.Outcome != want.outcome || mark.Reason != want.reason {
			t.Errorf("%s: decided %s/%s, want %s/%s", id, mark.Outcome, mark.Reason, want.outcome, want.reason)
		}
	}
}

// An item that alerted stays quiet for further messages while the owner has not dealt with it, for
// inboxcontext.NeedsYouAlertCooldown: three messages in a row are one alert.
func TestNeedsYouAlertCooldown(t *testing.T) {
	alerted := func(t *testing.T) (*Service, inboxNeedsYouAlert) {
		s, _ := newAlertService(t, "record", "")
		alertPut(s, alertChatItem("dm", "larkx", "dm", nil))
		first := waitAlertMarker(t, s, "dm", "100")
		if first.Outcome != inboxcontext.NeedsYouAlertRecorded || first.AlertedAt.IsZero() {
			t.Fatalf("first decision %+v, want an alert", first)
		}
		return s, first
	}

	t.Run("a new message within the quiet time does not alert again", func(t *testing.T) {
		s, first := alerted(t)
		alertNextMessage(s, "dm", "101")
		second := waitAlertMarker(t, s, "dm", "101")
		if second.Outcome != inboxcontext.NeedsYouAlertSkipped || second.Reason != inboxcontext.NeedsYouAlertRecent {
			t.Fatalf("decided %s/%s, want skipped/recent", second.Outcome, second.Reason)
		}
		if !second.AlertedAt.Equal(first.AlertedAt) {
			t.Fatalf("the quiet time restarted: %v, want %v", second.AlertedAt, first.AlertedAt)
		}
		alertNextMessage(s, "dm", "102")
		if third := waitAlertMarker(t, s, "dm", "102"); third.Reason != inboxcontext.NeedsYouAlertRecent {
			t.Fatalf("the third message decided %s/%s, want skipped/recent", third.Outcome, third.Reason)
		}
		// Two quiet decisions in a row are one chain entry beside the alert's.
		if entries := alertEntries(s, "dm"); len(entries) != 2 {
			t.Fatalf("chain entries %+v, want the alert and one quiet entry", entries)
		}
	})

	t.Run("a new message after the quiet time alerts again", func(t *testing.T) {
		s, first := alerted(t)
		s.inbox.mu.Lock()
		s.inbox.items["dm"].NeedsYouAlert.AlertedAt = time.Now().Add(-inboxcontext.NeedsYouAlertCooldown - time.Minute)
		s.inbox.mu.Unlock()
		alertNextMessage(s, "dm", "101")
		second := waitAlertMarker(t, s, "dm", "101")
		if second.Outcome != inboxcontext.NeedsYouAlertRecorded || !second.AlertedAt.After(first.AlertedAt.Add(-time.Second)) {
			t.Fatalf("decided %+v, want a new alert", second)
		}
	})

	t.Run("a new message after the owner read it alerts again", func(t *testing.T) {
		s, _ := alerted(t)
		s.inbox.mu.Lock()
		it := s.inbox.items["dm"]
		it.Read = true
		s.inbox.mu.Unlock()
		s.saveInbox(context.Background(), []*InboxItem{it})
		inboxNeedsYouAlertPasses.Wait()
		alertNextMessage(s, "dm", "101") // unread again
		if second := waitAlertMarker(t, s, "dm", "101"); second.Outcome != inboxcontext.NeedsYouAlertRecorded {
			t.Fatalf("decided %s/%s, want a new alert", second.Outcome, second.Reason)
		}
	})

	t.Run("a new message after the owner replied alerts again", func(t *testing.T) {
		s, _ := alerted(t)
		s.inbox.mu.Lock()
		it := s.inbox.items["dm"]
		s.inbox.noteSent(it, time.Now())
		s.inbox.mu.Unlock()
		s.saveInbox(context.Background(), []*InboxItem{it})
		inboxNeedsYouAlertPasses.Wait()
		alertNextMessage(s, "dm", "101")
		if second := waitAlertMarker(t, s, "dm", "101"); second.Outcome != inboxcontext.NeedsYouAlertRecorded {
			t.Fatalf("decided %s/%s, want a new alert", second.Outcome, second.Reason)
		}
	})
}

// alertBool is a connector's word on a sender: true outside the owner's organization, false a colleague.
func alertBool(v bool) *bool { return &v }

// alertReply is the owner's own reply in the source, as the inbox keeps it on an item once a connector reported it.
func alertReply(position string) *connectorwire.OwnerResponse {
	return &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "On it", Position: position}
}

// alertMarkerOf is the item's alert marker as it is now, nil for none.
func alertMarkerOf(s *Service, id string) *inboxNeedsYouAlert {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	if it := s.inbox.items[id]; it != nil && it.NeedsYouAlert != nil {
		mark := *it.NeedsYouAlert
		return &mark
	}
	return nil
}

// An item whose newest message the owner already answered in the source does not ring: the connector's report of the
// reply can reach the inbox before the item is decided (someone asks, the owner answers within seconds). The chain
// says why. A reaction is not an answer and rings as before; once the other side writes again the reply is off the
// item (takeOwnerResponse) and the new message rings as any other.
func TestNeedsYouAlertQuietOnceTheOwnerReplied(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	alertPut(s,
		alertChatItem("answered", "larkx", "mention", func(it *InboxItem) { it.OwnerResponse = alertReply("101") }),
		alertChatItem("reacted", "larkx", "mention", func(it *InboxItem) {
			it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: "OK", Position: "reaction:m1:OK"}
		}),
	)
	if mark := waitAlertMarker(t, s, "answered", "100"); mark.Outcome != inboxcontext.NeedsYouAlertSkipped ||
		mark.Reason != inboxcontext.NeedsYouAlertReplied || mark.NotificationID != "" || !mark.AlertedAt.IsZero() {
		t.Fatalf("answered: marker %+v, want skipped/replied without a notification", mark)
	}
	if entries := alertEntries(s, "answered"); len(entries) != 1 || entries[0].Detail != alertWhy(s, inboxcontext.NeedsYouAlertReplied) {
		t.Fatalf("answered: chain entries %+v, want one saying the owner already replied", entries)
	}
	if mark := waitAlertMarker(t, s, "reacted", "100"); mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != inboxcontext.NeedsYouAlertMention {
		t.Fatalf("reacted: marker %+v, want sent/mention: a reaction is not an answer", mark)
	}
	if pushes := alertPushes(f); len(pushes) != 1 || pushes[0].ID != inboxcontext.NeedsYouAlertID("reacted", "100") {
		t.Fatalf("pushed %+v, want the reacted item alone", pushes)
	}

	// The other side mentions the owner again: the reply went with the new message.
	s.inbox.mu.Lock()
	s.inbox.items["answered"].OwnerResponse = nil
	s.inbox.mu.Unlock()
	alertNextMessage(s, "answered", "102")
	if mark := waitAlertMarker(t, s, "answered", "102"); mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != inboxcontext.NeedsYouAlertMention {
		t.Fatalf("the next mention decided %s/%s, want sent/mention", mark.Outcome, mark.Reason)
	}
	if pushes := alertPushes(f); len(pushes) != 2 {
		t.Fatalf("pushed %+v, want the next mention too", pushes)
	}
}

// A direct chat stays quiet when the connector identifies the sender as external, and the chain says why. An unknown
// sender remains eligible: a connector that does not say leaves the sender not known, which rings as it did before the
// field, an outside contact too. A kind the scope already keeps quiet keeps its own reason.
// Group mentions are not judged by this word: TestNeedsYouAlertGroupMentionIsNotJudgedByTheLastSpeaker.
func TestNeedsYouAlertDirectChatStaysQuietForAnExternalSender(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	alertPut(s,
		alertChatItem("outside", "larkx", "dm", func(it *InboxItem) { it.SenderExternal = alertBool(true) }),
		alertChatItem("colleague", "larkx", "dm", func(it *InboxItem) { it.SenderExternal = alertBool(false) }),
		alertChatItem("unknown", "larkx", "dm", nil),
		alertChatItem("named-bot", "larkcli", "bot", func(it *InboxItem) { it.SenderExternal = alertBool(true) }),
	)
	for id, want := range map[string]struct{ outcome, reason string }{
		"outside":   {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertExternal},
		"colleague": {inboxcontext.NeedsYouAlertSent, inboxcontext.NeedsYouAlertDM},
		"unknown":   {inboxcontext.NeedsYouAlertSent, inboxcontext.NeedsYouAlertDM},
		"named-bot": {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertBot},
	} {
		if mark := waitAlertMarker(t, s, id, "100"); mark.Outcome != want.outcome || mark.Reason != want.reason {
			t.Errorf("%s: decided %s/%s, want %s/%s", id, mark.Outcome, mark.Reason, want.outcome, want.reason)
		}
	}
	if entries := alertEntries(s, "outside"); len(entries) != 1 || entries[0].Detail != alertWhy(s, inboxcontext.NeedsYouAlertExternal) {
		t.Errorf("outside: chain entries %+v, want one saying the sender is outside the organization", entries)
	}
	if pushes := alertPushes(f); len(pushes) != 2 {
		t.Fatalf("pushed %+v, want the colleague and the sender not known", pushes)
	}
	// The connector's word is the inbox's bookkeeping: the list never carries it.
	s.inbox.mu.Lock()
	listed := s.inbox.items["outside"].listed()
	s.inbox.mu.Unlock()
	if listed.SenderExternal != nil {
		t.Fatal("sender_external is listed")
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
func TestNeedsYouAlertGroupMentionIsNotJudgedByTheLastSpeaker(t *testing.T) {
	s, f := newAlertService(t, "record", "")
	mention := func(id string, lastSpeakerOutside *bool) *InboxItem {
		return alertChatItem(id, "larkx", "mention", func(it *InboxItem) { it.SenderExternal = lastSpeakerOutside })
	}
	alertPut(s,
		mention("colleague-then-outside", alertBool(true)),  // a colleague mentions the owner, an outside contact speaks next
		mention("outside-then-colleague", alertBool(false)), // gap: an outside contact mentions the owner, a colleague speaks next
		mention("both-mention", alertBool(true)),            // a colleague and an outside contact both mention the owner
		mention("outside-alone", alertBool(true)),           // gap: the only message is an outside contact's mention
		mention("not-known", nil),                           // the connector does not say who the last speaker is
	)
	for _, id := range []string{"colleague-then-outside", "outside-then-colleague", "both-mention", "outside-alone", "not-known"} {
		mark := waitAlertMarker(t, s, id, "100")
		if mark.Outcome != inboxcontext.NeedsYouAlertRecorded || mark.Reason != inboxcontext.NeedsYouAlertMention || mark.NotificationID != "" {
			t.Errorf("%s: marker %+v, want recorded/mention without a notification", id, mark)
		}
		if entries := alertEntries(s, id); len(entries) != 1 || entries[0].Detail != alertWhy(s, inboxcontext.NeedsYouAlertMention) {
			t.Errorf("%s: chain entries %+v, want one saying the owner was mentioned", id, entries)
		}
	}

	// The other order of events: the mention was decided before the next speaker wrote. Their message is one more of
	// an item that just alerted, and is quiet for that, not for who wrote it.
	s.inbox.mu.Lock()
	s.inbox.items["not-known"].SenderExternal = alertBool(true)
	s.inbox.mu.Unlock()
	alertNextMessage(s, "not-known", "101")
	if mark := waitAlertMarker(t, s, "not-known", "101"); mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.Reason != inboxcontext.NeedsYouAlertRecent {
		t.Errorf("an outside contact's answer after the decision: decided %s/%s, want skipped/recent", mark.Outcome, mark.Reason)
	}
	if pushes := alertPushes(f); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}
}

// The same holds for a message that joins an item its processing conversation takes new messages for
// (TestNeedsYouAlertDecidesAMentionThatJoinsAHandledItem): a mention is decided as a mention whoever spoke last, and
// a direct message from an outside contact stays quiet.
func TestNeedsYouAlertJudgesAJoiningMessageBySenderOnlyInADirectChat(t *testing.T) {
	s, f := newAlertService(t, "record", "")
	before := time.Now().Add(-time.Hour).UTC()
	// The item's earlier messages (up to 100) were decided before and its conversation concluded it as FYI; 101 just
	// joined, and the connector says its sender is an outside contact.
	concluded := func(it *InboxItem) {
		it.Last, it.TriagedAt = "101", "101"
		it.NeedsYouAlert = &inboxNeedsYouAlert{Of: "100", Reason: inboxcontext.NeedsYouAlertGroupNoMention,
			Outcome: inboxcontext.NeedsYouAlertSkipped, At: before}
		it.Tier = TierFYI
		it.Agent = &InboxAgent{State: AgentSkipped, MachineID: "server", SessionID: "s-" + it.ID}
		it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingDone, MachineID: "server", SessionID: "s-" + it.ID}
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "Nothing to do"}
		it.SuggestSeq = 1
		it.SenderExternal = alertBool(true)
	}
	alertPut(s,
		alertChatItem("concluded-mention", "larkx", "mention", concluded),
		alertChatItem("concluded-dm", "larkx", "dm", concluded),
	)
	s.inbox.mu.Lock()
	for _, id := range []string{"concluded-mention", "concluded-dm"} {
		if got := s.inbox.items[id].status(); got != StatusFYI {
			t.Errorf("%s: status %q, want %q: the case must stay outside Needs you", id, got, StatusFYI)
		}
	}
	s.inbox.mu.Unlock()
	for id, want := range map[string]struct{ outcome, reason string }{
		"concluded-mention": {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention},
		"concluded-dm":      {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertExternal},
	} {
		if mark := waitAlertMarker(t, s, id, "101"); mark.Outcome != want.outcome || mark.Reason != want.reason {
			t.Errorf("%s: decided %s/%s, want %s/%s for the message that joined", id, mark.Outcome, mark.Reason, want.outcome, want.reason)
		}
	}
	if pushes := alertPushes(f); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}
}

// The do-not-alert list is matched in a group mention as it was: by the chat's id, and by the id of the newest
// message's sender. That sender is the last speaker again and need not be the one who mentioned the owner
// (needsYouAlertIDs); the list is the owner's own, and nothing it kept quiet alerts now. An outside last speaker who
// is not listed leaves the mention an alert.
func TestNeedsYouAlertQuietListInAGroupMention(t *testing.T) {
	s, _ := newAlertService(t, "record", "chat-listed-chat, sender-listed-speaker")
	outside := func(it *InboxItem) { it.SenderExternal = alertBool(true) }
	alertPut(s,
		alertChatItem("listed-chat", "larkx", "mention", outside),
		alertChatItem("listed-speaker", "larkx", "mention", outside),
		alertChatItem("unlisted", "larkx", "mention", outside),
	)
	for id, want := range map[string]struct{ outcome, reason string }{
		"listed-chat":    {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertListed},
		"listed-speaker": {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertListed},
		"unlisted":       {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention},
	} {
		if mark := waitAlertMarker(t, s, id, "100"); mark.Outcome != want.outcome || mark.Reason != want.reason {
			t.Errorf("%s: decided %s/%s, want %s/%s", id, mark.Outcome, mark.Reason, want.outcome, want.reason)
		}
	}
}

// What a connector says of the newest message's sender reaches the item with that message, and only what it says: a
// thing without the field, or with a null, leaves the sender not known, whatever an earlier message said.
func TestConnectorThingSenderExternalReachesTheItem(t *testing.T) {
	for name, c := range map[string]struct {
		raw  string
		want *bool
	}{
		"left out":  {`{"thread":"chat-1","kind":"dm","last":"2"}`, nil},
		"null":      {`{"thread":"chat-1","kind":"dm","last":"2","sender_external":null}`, nil},
		"outside":   {`{"thread":"chat-1","kind":"dm","last":"2","sender_external":true}`, alertBool(true)},
		"colleague": {`{"thread":"chat-1","kind":"dm","last":"2","sender_external":false}`, alertBool(false)},
	} {
		var thing connector.InboxThing
		if err := json.Unmarshal([]byte(c.raw), &thing); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		it := &InboxItem{ID: "example:1", Source: "example", Last: "1", SenderExternal: alertBool(true)} // the message before
		fillConnectorItem(it, thing)
		got := it.SenderExternal
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: the item holds %v, want %v", name, got, c.want)
		}
		if got != nil && got == thing.SenderExternal {
			t.Errorf("%s: the item shares the thing's value instead of keeping its own", name)
		}
	}
}

// A new mention or direct message that joins an item its processing conversation takes new messages for is decided
// once, whatever tier the item had: triage never sorts that message, so the item's section does not move for it, and
// it used never to ring. A colleague's mention on an item the conversation had concluded as FYI rings; so does a
// direct message on one it is still working on. Group talk that does not mention the owner stays as it was, and so
// does an FYI item no conversation holds: its new message is sorted by triage, and rings if that makes it Needs you.
func TestNeedsYouAlertDecidesAMentionThatJoinsAHandledItem(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	before := time.Now().Add(-time.Hour).UTC()
	// The item's earlier messages (up to 100) were decided before; 101 is the message that just joined.
	joined := func(it *InboxItem) {
		it.Last, it.TriagedAt = "101", "101"
		it.NeedsYouAlert = &inboxNeedsYouAlert{Of: "100", Reason: inboxcontext.NeedsYouAlertGroupNoMention,
			Outcome: inboxcontext.NeedsYouAlertSkipped, At: before}
	}
	concluded := func(it *InboxItem) {
		joined(it)
		it.Tier = TierFYI
		it.Agent = &InboxAgent{State: AgentSkipped, MachineID: "server", SessionID: "s-" + it.ID}
		it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingDone, MachineID: "server", SessionID: "s-" + it.ID}
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "Nothing to do"}
		it.SuggestSeq = 1
	}
	alertPut(s,
		alertChatItem("concluded-mention", "larkx", "mention", concluded),
		alertChatItem("working-dm", "larkx", "dm", func(it *InboxItem) {
			joined(it)
			it.Agent = &InboxAgent{State: AgentRunning, MachineID: "server", SessionID: "s-working"}
			it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingLooking, MachineID: "server", SessionID: "s-working"}
		}),
		alertChatItem("concluded-group", "larkx", "group", concluded),
		alertChatItem("fyi-mention", "larkx", "mention", func(it *InboxItem) {
			joined(it)
			it.Tier = TierFYI
		}),
	)
	s.inbox.mu.Lock()
	for id, want := range map[string]string{"concluded-mention": StatusFYI, "working-dm": StatusWorking, "concluded-group": StatusFYI, "fyi-mention": StatusFYI} {
		if got := s.inbox.items[id].status(); got != want {
			t.Errorf("%s: status %q, want %q: the case must stay outside Needs you", id, got, want)
		}
	}
	s.inbox.mu.Unlock()

	for id, reason := range map[string]string{"concluded-mention": inboxcontext.NeedsYouAlertMention, "working-dm": inboxcontext.NeedsYouAlertDM} {
		mark := waitAlertMarker(t, s, id, "101")
		if mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != reason || mark.NotificationID != inboxcontext.NeedsYouAlertID(id, "101") {
			t.Errorf("%s: marker %+v, want sent/%s for the message that joined", id, mark, reason)
		}
	}
	inboxNeedsYouAlertPasses.Wait()
	for _, id := range []string{"concluded-group", "fyi-mention"} {
		if mark := alertMarkerOf(s, id); mark == nil || mark.Of != "100" || !mark.At.Equal(before) || len(alertEntries(s, id)) != 0 {
			t.Errorf("%s: decided again (%+v, entries %+v), want it left as it was", id, mark, alertEntries(s, id))
		}
	}
	if pushes := alertPushes(f); len(pushes) != 2 {
		t.Fatalf("pushed %+v, want the mention and the direct message that joined", pushes)
	}

	// The same messages saved again decide nothing more.
	s.inbox.mu.Lock()
	it := s.inbox.items["concluded-mention"]
	it.Title = "Example chat, renamed"
	s.inbox.mu.Unlock()
	s.saveInbox(context.Background(), []*InboxItem{it})
	inboxNeedsYouAlertPasses.Wait()
	if pushes := alertPushes(f); len(pushes) != 2 || len(alertEntries(s, "concluded-mention")) != 1 {
		t.Fatalf("the same messages were decided again: pushes %+v, entries %+v", pushes, alertEntries(s, "concluded-mention"))
	}
}

// A new version alerts nobody for what was already there. An item that only the new rule makes due (a mention on an
// item its conversation concluded) is decided once as old. An item alerted before the restart that holds the owner's
// reply is judged again after it (the settle pass forgot its verdicts): filed, or given a to-do. Neither moves its
// newest message, so neither is decided again, and nothing rings.
func TestNeedsYouAlertStaysQuietForWhatWasThereBeforeARestart(t *testing.T) {
	s, f := newAlertService(t, "on", "")
	s.born = time.Now().Add(time.Hour) // everything below was in the inbox before this process started
	before := time.Now().Add(-time.Hour).UTC()
	alerted := func(it *InboxItem) {
		it.NeedsYouAlert = &inboxNeedsYouAlert{Of: "100", Reason: inboxcontext.NeedsYouAlertDM, Outcome: inboxcontext.NeedsYouAlertSent,
			NotificationID: inboxcontext.NeedsYouAlertID(it.ID, "100"), At: before, AlertedAt: before}
		it.OwnerResponse = alertReply("101")
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "A draft from before the reply", At: before}
		it.SuggestSeq = 1
	}
	alertPut(s,
		alertChatItem("concluded", "larkx", "mention", func(it *InboxItem) {
			it.Tier = TierFYI
			it.Agent = &InboxAgent{State: AgentSkipped, MachineID: "server", SessionID: "s1"}
			it.Handling = &InboxHandling{Owner: HandlingOwner, State: HandlingDone, MachineID: "server", SessionID: "s1"}
			it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestConclusion, Text: "Nothing to do"}
			it.SuggestSeq = 1
		}),
		alertChatItem("answered", "larkx", "dm", alerted),
		alertChatItem("promised", "larkx", "dm", alerted),
	)
	if mark := waitAlertMarker(t, s, "concluded", "100"); mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.Reason != inboxcontext.NeedsYouAlertOld {
		t.Fatalf("concluded: decided %s/%s, want skipped/old", mark.Outcome, mark.Reason)
	}
	inboxNeedsYouAlertPasses.Wait()

	// The reply each item holds is judged again: one is filed on it, the other gets the to-do the owner took on.
	now := time.Now()
	s.inbox.mu.Lock()
	answered, promised := s.inbox.items["answered"], s.inbox.items["promised"]
	s.inbox.settleItem(answered, SettledReplied, "", "101", "101", now)
	offered := s.inbox.offerFollowUpTodo(promised, "Send the draft tomorrow", now)
	answeredOpen, promisedStatus := answered.open(), promised.status()
	s.inbox.mu.Unlock()
	if answeredOpen || !offered || promisedStatus != StatusAction {
		t.Fatalf("the cases are not what they say: answered open %v, to-do offered %v, promised status %q", answeredOpen, offered, promisedStatus)
	}
	s.saveInbox(context.Background(), []*InboxItem{answered, promised})
	inboxNeedsYouAlertPasses.Wait()

	for _, id := range []string{"answered", "promised"} {
		if mark := alertMarkerOf(s, id); mark == nil || mark.Of != "100" || !mark.At.Equal(before) || len(alertEntries(s, id)) != 0 {
			t.Errorf("%s: decided again after its reply was judged (%+v, entries %+v)", id, mark, alertEntries(s, id))
		}
	}
	if pushes := alertPushes(f); len(pushes) != 0 {
		t.Fatalf("a restart pushed %+v", pushes)
	}
}
