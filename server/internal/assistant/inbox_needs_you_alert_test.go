//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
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
