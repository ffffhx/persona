package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// These tests drive the needs-you alert through the assistant as it is wired: a connector's round brings the items
// in (InboxCollected), and what the alert did is read where an owner or the hub would find it: the stored item (its
// marker and chain), the push the hub was asked for, the notifications log's list and the inbox's list. The rules
// themselves are tested in inboxcontext (needs_you_alert_pass_test.go).

// alertHub is the fake hub that keeps the pushes it is asked for and answers them as told.
type alertHub struct {
	draftServiceHub
	pmu    sync.Mutex
	pushes []assistant.Notification
	result assistant.NotifyResult
	fail   bool
}

func (h *alertHub) NotifyRequest(_ context.Context, r assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	if h.fail {
		return assistant.NotifyResult{}, errors.New("the hub is away")
	}
	h.pushes = append(h.pushes, r.Notification)
	return h.result, nil
}

// alerts are the needs-you alerts the hub was asked to push.
func (h *alertHub) alerts() []assistant.Notification {
	h.pmu.Lock()
	defer h.pmu.Unlock()
	var out []assistant.Notification
	for _, n := range h.pushes {
		if strings.HasPrefix(n.ID, "inbox-needs-you-") {
			out = append(out, n)
		}
	}
	return out
}

// newAlertWiring is an assistant on a fake hub and an in-memory store whose needs-you alert runs in mode.
func newAlertWiring(t *testing.T, mode string, st *draftServiceMemStore) (*assistant.Service, *alertHub) {
	t.Helper()
	t.Setenv(inboxcontext.NeedsYouAlertEnv, mode)
	t.Setenv(inboxcontext.NeedsYouAlertQuietEnv, "")
	hub := &alertHub{draftServiceHub: draftServiceHub{hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: w.Placement{MachineID: "mac"}}}}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	stopAssistant(t, svc)
	return svc, hub
}

// alertThing is a chat thing as a connector's rules sort it into "Needs you": the kind as the connector writes it,
// one message, and the sender's and the chat's ids in its tags.
func alertThing(thread, kind, last string, change func(*connector.InboxThing)) connector.InboxThing {
	thing := connector.InboxThing{Thread: thread, Kind: kind, Title: "Example chat", Sender: "Example Sender", Preview: "hello",
		Last: last, At: time.Now().UTC(), Tier: connector.TierAction,
		Tags: []connector.Tag{{Key: connector.TagSender, Value: "sender-" + thread}, {Key: connector.TagChat, Value: "chat-" + thread}}}
	if change != nil {
		change(&thing)
	}
	return thing
}

// collectAlertThings hands the assistant one round of the larkx chat connector and waits for the inbox's own passes.
func collectAlertThings(t *testing.T, svc *assistant.Service, things ...connector.InboxThing) {
	t.Helper()
	if err := svc.InboxCollected(t.Context(), w.InboxRound{Sources: []w.InboxSource{{ID: "larkx", Name: "Chat", Things: things}}}); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	assistant.WaitInbox(svc)
}

// storedAlertItem is the stored item of thread once settled says its alert decision is the one waited for. The pass
// runs on its own goroutine after the inbox changed, so the store is read until it has saved.
func storedAlertItem(t *testing.T, st *draftServiceMemStore, thread string, settled func(assistant.InboxItem) bool) assistant.InboxItem {
	t.Helper()
	var last assistant.InboxItem
	found := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		st.mu.Lock()
		for _, raw := range st.inbox {
			var it assistant.InboxItem
			if json.Unmarshal(raw, &it) == nil && it.Connector != nil && it.Connector.Thread == thread {
				last, found = it, true
			}
		}
		st.mu.Unlock()
		if found && settled(last) {
			return last
		}
	}
	t.Fatalf("thread %s: no stored item with the decision waited for (found %v): marker %+v, chain %+v", thread, found, last.NeedsYouAlert, last.Chain)
	return last
}

// alertDecided says the item's messages up to of have a settled decision.
func alertDecided(of string) func(assistant.InboxItem) bool {
	return func(it assistant.InboxItem) bool {
		return it.NeedsYouAlert != nil && it.NeedsYouAlert.Of == of && it.NeedsYouAlert.Outcome != inboxcontext.NeedsYouAlertPending &&
			len(alertChainEntries(it)) > 0
	}
}

// alertChainEntries are the item's alert chain entries, oldest first.
func alertChainEntries(it assistant.InboxItem) []assistant.InboxChainEntry {
	var out []assistant.InboxChainEntry
	for _, e := range it.Chain {
		if e.Kind == inboxcontext.NeedsYouAlertChain {
			out = append(out, e)
		}
	}
	return out
}

// alertGet reads path as the owner's app does.
func alertGet(t *testing.T, svc *assistant.Service, path string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: HTTP %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// alertRecords are the notifications log's records of needs-you alerts, by notification id, as its list gives them.
func alertRecords(t *testing.T, svc *assistant.Service) map[string]w.NotificationRecord {
	t.Helper()
	var list w.NotificationsResponse
	if err := json.Unmarshal(alertGet(t, svc, "/api/v1/assistant/notifications"), &list); err != nil {
		t.Fatalf("the notifications list: %v", err)
	}
	out := map[string]w.NotificationRecord{}
	for _, rec := range list.Notifications {
		if strings.HasPrefix(string(rec.ID), "inbox-needs-you-") {
			out[string(rec.ID)] = rec
		}
	}
	return out
}

// When the alert is on, an item that enters "Needs you" in scope rings once through the assistant's push entry: a
// decision-class P0 push with its own id as the related key that opens the item. The item's marker and chain keep
// the decision, the chain entry is the assistant's and names the notification, and the notifications log holds a
// record under the same id that names the item: each is found from the other. The list never carries the marker.
func TestNeedsYouAlertRingsThroughTheAssistantsPushEntry(t *testing.T) {
	st := newDraftServiceMemStore()
	svc, hub := newAlertWiring(t, "on", st)
	collectAlertThings(t, svc,
		alertThing("dm-1", assistant.KindDM, "100", nil),
		alertThing("mention-1", assistant.KindMention, "100", nil),
		alertThing("group-1", assistant.KindGroup, "100", nil),
	)
	records := map[string]string{} // notification id → item id
	for thread, reason := range map[string]string{"dm-1": inboxcontext.NeedsYouAlertDM, "mention-1": inboxcontext.NeedsYouAlertMention} {
		it := storedAlertItem(t, st, thread, alertDecided("100"))
		mark, wantID := it.NeedsYouAlert, inboxcontext.NeedsYouAlertID(it.ID, "100")
		if mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != reason || mark.NotificationID != wantID || mark.AlertedAt.IsZero() {
			t.Errorf("%s: marker %+v, want sent/%s with notification %s", thread, mark, reason, wantID)
		}
		entries := alertChainEntries(it)
		if len(entries) != 1 || entries[0].Via != assistant.ViaAssistant || entries[0].Text == "" || entries[0].ID == "" ||
			!strings.HasSuffix(entries[0].Detail, " · "+wantID) {
			t.Errorf("%s: chain entries %+v, want one of the assistant's that names %s", thread, entries, wantID)
		}
		records[wantID] = it.ID
	}
	group := storedAlertItem(t, st, "group-1", alertDecided("100"))
	if mark := group.NeedsYouAlert; mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.Reason != inboxcontext.NeedsYouAlertGroupNoMention || mark.NotificationID != "" {
		t.Errorf("group: marker %+v, want skipped/group_no_mention without a notification", mark)
	}

	pushes := hub.alerts()
	if len(pushes) != 2 {
		t.Fatalf("pushed %+v, want the direct chat and the mention", pushes)
	}
	for _, n := range pushes {
		if n.Kind != assistant.NotifyPush || n.GateClass != w.PushGateDecision || n.Level != w.LevelP0 || n.RelatedKey != n.ID ||
			n.Title == "" || !strings.Contains(n.Body, "hello") {
			t.Errorf("push %+v: want a decision-class P0 keyed by its own id, with the chat's name and the preview", n)
		}
		if item := records[n.ID]; item == "" || n.Link != "/inbox/"+item || !w.PushLinkOK(n.Link) {
			t.Errorf("push %s does not open its item %q: link %q", n.ID, item, n.Link)
		}
	}
	recs := alertRecords(t, svc)
	if len(recs) != 2 {
		t.Fatalf("notification records %+v, want one for each push", recs)
	}
	for id, item := range records {
		if rec, ok := recs[id]; !ok || string(rec.InboxItemID) != item || rec.Source != "inbox_needs_you" || rec.Held || rec.DeliveryFailed {
			t.Errorf("record of %s: %+v, want one that names item %s", id, rec, item)
		}
	}
	if list := string(alertGet(t, svc, "/api/v1/inbox")); !strings.Contains(list, "Example chat") ||
		strings.Contains(list, "needs_you_alert") || strings.Contains(list, "sender_external") {
		t.Errorf("the list carries the alert's bookkeeping, or no item at all: %s", list)
	}

	// A further message inside the quiet time pushes nothing; the chain says the item alerted moments ago.
	collectAlertThings(t, svc, alertThing("dm-1", assistant.KindDM, "101", nil))
	next := storedAlertItem(t, st, "dm-1", alertDecided("101"))
	if mark := next.NeedsYouAlert; mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.Reason != inboxcontext.NeedsYouAlertRecent {
		t.Fatalf("the next message decided %s/%s, want skipped/recent", mark.Outcome, mark.Reason)
	}
	if entries := alertChainEntries(next); len(entries) != 2 {
		t.Errorf("chain entries %+v, want the alert and the quiet decision", entries)
	}
	if again := hub.alerts(); len(again) != 2 {
		t.Fatalf("a message inside the quiet time pushed: %+v", again)
	}
}

// A push the hub holds back and a request that fails are written down as what they are: on the item's chain with
// what the hub said, and in the notifications log's record of the alert.
func TestNeedsYouAlertRecordsWhatTheHubDidWithThePush(t *testing.T) {
	for name, c := range map[string]struct {
		prepare      func(*alertHub)
		outcome      string
		hubSaid      string
		held, failed bool
	}{
		"held by the hub": {func(h *alertHub) { h.result = assistant.NotifyResult{Held: true, Reason: "ln_p1"} }, inboxcontext.NeedsYouAlertHeld, "ln_p1", true, false},
		"request failed":  {func(h *alertHub) { h.fail = true }, inboxcontext.NeedsYouAlertFailed, "request_failed", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			st := newDraftServiceMemStore()
			svc, hub := newAlertWiring(t, "on", st)
			c.prepare(hub)
			collectAlertThings(t, svc, alertThing("dm-1", assistant.KindDM, "100", nil))
			it := storedAlertItem(t, st, "dm-1", alertDecided("100"))
			mark, wantID := it.NeedsYouAlert, inboxcontext.NeedsYouAlertID(it.ID, "100")
			if mark.Outcome != c.outcome || mark.Reason != inboxcontext.NeedsYouAlertDM || mark.NotificationID != wantID || !mark.AlertedAt.IsZero() {
				t.Fatalf("marker %+v, want %s/dm with notification %s and no quiet time started", mark, c.outcome, wantID)
			}
			if entries := alertChainEntries(it); len(entries) != 1 || !strings.HasSuffix(entries[0].Detail, " · "+c.hubSaid+" · "+wantID) {
				t.Fatalf("chain entries %+v, want one saying %q and naming %s", entries, c.hubSaid, wantID)
			}
			rec, ok := alertRecords(t, svc)[wantID]
			if !ok || string(rec.InboxItemID) != it.ID || rec.Held != c.held || rec.DeliveryFailed != c.failed || (c.held && rec.HeldReason != c.hubSaid) {
				t.Fatalf("notification record %+v (found %v), want item %s held %v failed %v", rec, ok, it.ID, c.held, c.failed)
			}
		})
	}
}

// In record mode the decisions are written and nobody is alerted. What a connector says of the newest message's
// sender reaches the item with that message, and only what it says: a direct chat with an outside sender stays
// quiet, a group mention is not judged by its last speaker, and a later message that says nothing leaves the sender
// not known, whatever the message before it said.
func TestNeedsYouAlertRecordModeAndTheConnectorsWordOnTheSender(t *testing.T) {
	st := newDraftServiceMemStore()
	svc, hub := newAlertWiring(t, "record", st)
	outside, colleague := true, false
	collectAlertThings(t, svc,
		alertThing("outside", assistant.KindDM, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &outside }),
		alertThing("colleague", assistant.KindDM, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &colleague }),
		alertThing("unknown", assistant.KindDM, "100", nil),
		alertThing("mention", assistant.KindMention, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &outside }),
	)
	for thread, want := range map[string]struct {
		outcome, reason string
		external        *bool
	}{
		"outside":   {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertExternal, &outside},
		"colleague": {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertDM, &colleague},
		"unknown":   {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertDM, nil},
		"mention":   {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention, &outside},
	} {
		it := storedAlertItem(t, st, thread, alertDecided("100"))
		if mark := it.NeedsYouAlert; mark.Outcome != want.outcome || mark.Reason != want.reason || mark.NotificationID != "" {
			t.Errorf("%s: decided %+v, want %s/%s without a notification", thread, mark, want.outcome, want.reason)
		}
		if got := it.SenderExternal; (got == nil) != (want.external == nil) || got != nil && *got != *want.external {
			t.Errorf("%s: the item holds sender_external %v, want %v", thread, got, want.external)
		}
		if entries := alertChainEntries(it); len(entries) != 1 || entries[0].Text == "" || entries[0].Detail == "" || entries[0].Via != assistant.ViaAssistant {
			t.Errorf("%s: chain entries %+v, want one with text and reason", thread, entries)
		}
	}

	// The outside contact's chat moves on with a message the connector says nothing of.
	collectAlertThings(t, svc, alertThing("outside", assistant.KindDM, "101", nil))
	next := storedAlertItem(t, st, "outside", alertDecided("101"))
	if next.SenderExternal != nil {
		t.Errorf("the item kept the word on the message before: %v", *next.SenderExternal)
	}
	if mark := next.NeedsYouAlert; mark.Outcome != inboxcontext.NeedsYouAlertRecorded || mark.Reason != inboxcontext.NeedsYouAlertDM {
		t.Errorf("a message whose sender is not known decided %s/%s, want recorded/dm", mark.Outcome, mark.Reason)
	}
	if pushes := hub.alerts(); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}
	if recs := alertRecords(t, svc); len(recs) != 0 {
		t.Fatalf("record mode wrote notification records %+v", recs)
	}
}

// Off (the default) decides nothing and writes nothing. A restart alerts nobody for what was already there: with
// the alert switched on over the same store, the item that waited is written down as old, an item decided before
// stays as it was, and only what comes in afterwards rings.
func TestNeedsYouAlertOffByDefaultAndQuietAfterARestart(t *testing.T) {
	st := newDraftServiceMemStore()
	off, hub := newAlertWiring(t, "", st)
	collectAlertThings(t, off, alertThing("waited", assistant.KindDM, "100", nil))
	waited := storedAlertItem(t, st, "waited", func(assistant.InboxItem) bool { return true })
	time.Sleep(200 * time.Millisecond) // a pass, if one had started, would have saved by now
	waited = storedAlertItem(t, st, "waited", func(assistant.InboxItem) bool { return true })
	if waited.NeedsYouAlert != nil || len(alertChainEntries(waited)) != 0 || len(hub.alerts()) != 0 {
		t.Fatalf("off decided %+v, wrote %+v, pushed %+v", waited.NeedsYouAlert, alertChainEntries(waited), hub.alerts())
	}

	recorded, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, recorded, alertThing("decided", assistant.KindDM, "100", nil))
	decided := storedAlertItem(t, st, "decided", alertDecided("100"))
	if mark := decided.NeedsYouAlert; mark.Outcome != inboxcontext.NeedsYouAlertRecorded {
		t.Fatalf("decided: %+v, want recorded before the restart", mark)
	}

	time.Sleep(20 * time.Millisecond) // the next process starts after everything above came in
	on, hub := newAlertWiring(t, "on", st)
	collectAlertThings(t, on, alertThing("new", assistant.KindDM, "100", nil))
	if mark := storedAlertItem(t, st, "new", alertDecided("100")).NeedsYouAlert; mark.Outcome != inboxcontext.NeedsYouAlertSent || mark.Reason != inboxcontext.NeedsYouAlertDM {
		t.Fatalf("new: decided %s/%s, want sent/dm", mark.Outcome, mark.Reason)
	}
	if mark := storedAlertItem(t, st, "waited", alertDecided("100")).NeedsYouAlert; mark.Outcome != inboxcontext.NeedsYouAlertSkipped || mark.Reason != inboxcontext.NeedsYouAlertOld {
		t.Fatalf("waited: decided %s/%s, want skipped/old", mark.Outcome, mark.Reason)
	}
	again := storedAlertItem(t, st, "decided", alertDecided("100"))
	if mark := again.NeedsYouAlert; !mark.At.Equal(decided.NeedsYouAlert.At) || mark.Outcome != inboxcontext.NeedsYouAlertRecorded || len(alertChainEntries(again)) != 1 {
		t.Errorf("decided: decided again after the restart: %+v, entries %+v", mark, alertChainEntries(again))
	}
	if pushes := hub.alerts(); len(pushes) != 1 || !strings.HasSuffix(pushes[0].Link, "/"+storedAlertItem(t, st, "new", alertDecided("100")).ID) {
		t.Fatalf("a restart pushed %+v, want the new item alone", pushes)
	}
}
