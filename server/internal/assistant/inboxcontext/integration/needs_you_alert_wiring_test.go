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
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// These tests drive the needs-you alert through the assistant as it is wired: a connector's round brings the items
// in (InboxCollected), and what the alert did is read where an owner or the hub would find it: the stored item (its
// marker and chain), the push the hub was asked for, the notifications log's list and the inbox's list. The rules
// themselves are tested in inboxcontext (needs_you_alert_pass_test.go).

// alertHub is the fake hub that keeps the pushes it is asked for and answers them as told: unless told otherwise,
// that it handed the push to one device, as a hub that reports its devices does.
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
	if h.result == (assistant.NotifyResult{}) {
		devices := 1
		return assistant.NotifyResult{OK: true, Devices: &devices}, nil
	}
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
func newAlertWiring(t *testing.T, mode string, st assistant.Store) (*assistant.Service, *alertHub) {
	t.Helper()
	t.Setenv(inboxcontext.NeedsYouAlertEnv, mode)
	t.Setenv(inboxcontext.NeedsYouAlertQuietEnv, "")
	return startAlertWiring(t, st)
}

// startAlertWiring is the assistant of newAlertWiring, with the alert's mode as the environment has it.
func startAlertWiring(t *testing.T, st assistant.Store) (*assistant.Service, *alertHub) {
	t.Helper()
	hub := &alertHub{draftServiceHub: draftServiceHub{hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: w.Placement{MachineID: "mac"}}}}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	stopAssistant(t, svc)
	return svc, hub
}

// alertThing is a chat thing as a connector's rules sort it into "Needs you": the kind as the connector writes it,
// one message, and the sender's and the chat's ids in its tags. A direct chat's sender is one the connector confirmed
// as a colleague, as a Feishu direct chat must be to alert: it says so of its one unanswered message, and that the
// sender is not outside the organization. change says otherwise.
func alertThing(thread, kind, last string, change func(*connector.InboxThing)) connector.InboxThing {
	thing := connector.InboxThing{Thread: thread, Kind: kind, Title: "Example chat", Sender: "Example Sender", Preview: "hello",
		Last: last, At: time.Now().UTC(), Tier: connector.TierAction,
		Tags: []connector.Tag{{Key: connector.TagSender, Value: "sender-" + thread}, {Key: connector.TagChat, Value: "chat-" + thread}}}
	if kind == assistant.KindDM {
		colleague := false
		thing.SenderExternal = &colleague
		thing.Messages = []connectorwire.ThingMessage{{ID: "m-" + last, SenderID: "sender-" + thread, SenderKind: connectorwire.ThingSenderColleague}}
	}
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

// readAlertItem is the stored item of thread as the store holds it now, without waiting.
func readAlertItem(st *draftServiceMemStore, thread string) (found assistant.InboxItem, ok bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, raw := range st.inbox {
		var it assistant.InboxItem
		if json.Unmarshal(raw, &it) == nil && it.Connector != nil && it.Connector.Thread == thread {
			found, ok = it, true
		}
	}
	return found, ok
}

// storedAlertItem is the stored item of thread once settled says its alert decision is the one waited for. The pass
// runs on its own goroutine after the inbox changed, so the store is read until it has saved.
func storedAlertItem(t *testing.T, st *draftServiceMemStore, thread string, settled func(assistant.InboxItem) bool) assistant.InboxItem {
	t.Helper()
	var last assistant.InboxItem
	found := false
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if it, ok := readAlertItem(st, thread); ok {
			last, found = it, true
		}
		if found && settled(last) {
			return last
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("thread %s: no stored item with the decision waited for (found %v): marker %+v, chain %+v", thread, found, last.NeedsYouAlert, last.Chain)
			return last
		}
	}
}

// alertClockPast waits until the clock reads later than every one of times. An assistant started then counts what
// arrived by those times as having waited since before its start, whatever the clock's resolution.
func alertClockPast(t *testing.T, times ...time.Time) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for _, at := range times {
		for !time.Now().After(at) {
			select {
			case <-tick.C:
			case <-deadline.C:
				t.Fatalf("the clock did not pass %v within the wait", at)
			}
		}
	}
}

// alertDecided says the item's messages up to of have a settled decision.
func alertDecided(of string) func(assistant.InboxItem) bool {
	return func(it assistant.InboxItem) bool {
		return it.NeedsYouAlert != nil && it.NeedsYouAlert.Of() == of && it.NeedsYouAlert.Outcome() != inboxcontext.NeedsYouAlertPending &&
			len(alertChainEntries(it)) > 0
	}
}

// alertChainEntries are the item's alert decisions as its listing shows them among its chain's entries, oldest
// first. The stored chain holds none (TestNeedsYouAlertRecordLeavesTheStoredChainAsItIsWithTheAlertOff).
func alertChainEntries(it assistant.InboxItem) []assistant.InboxChainEntry {
	var out []assistant.InboxChainEntry
	for _, e := range it.Listed().Chain {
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

// alertListedItems are the items an inbox list carries, by id, each as the keys the list wrote for it.
func alertListedItems(t *testing.T, list string) map[string]map[string]json.RawMessage {
	t.Helper()
	var got struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(list), &got); err != nil {
		t.Fatalf("the inbox list %s: %v", list, err)
	}
	items := map[string]map[string]json.RawMessage{}
	for _, it := range got.Items {
		var id string
		if err := json.Unmarshal(it["id"], &id); err != nil || id == "" {
			t.Fatalf("a listed item without an id (%v): %s", err, list)
		}
		items[id] = it
	}
	return items
}

// alertListedIDs are the ids of the items an inbox list carries.
func alertListedIDs(t *testing.T, list string) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for id := range alertListedItems(t, list) {
		ids[id] = true
	}
	return ids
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

// savedAlertRecords are the needs-you alert records the notifications log has saved in the store. It reads the
// store's memory and no service, so it also works once the assistant has stopped.
func savedAlertRecords(t *testing.T, st *draftServiceMemStore) []w.NotificationRecord {
	t.Helper()
	var saved struct {
		Items []w.NotificationRecord `json:"items"`
	}
	if _, err := st.Setting(context.Background(), notifylog.LogSettingKey, &saved); err != nil {
		t.Fatalf("the saved notifications log: %v", err)
	}
	var out []w.NotificationRecord
	for _, rec := range saved.Items {
		if strings.HasPrefix(string(rec.ID), "inbox-needs-you-") {
			out = append(out, rec)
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
		if mark.Outcome() != inboxcontext.NeedsYouAlertSent || mark.Reason() != reason || mark.NotificationID() != wantID || mark.AlertedAt().IsZero() {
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
	if mark := group.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSkipped || mark.Reason() != inboxcontext.NeedsYouAlertGroupNoMention || mark.NotificationID() != "" {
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
	saved := savedAlertRecords(t, st)
	if len(saved) != 2 {
		t.Fatalf("saved notification records %+v, want the two the list gives", saved)
	}
	savedItems := map[string]string{} // notification id → item id, as the store holds them
	for _, rec := range saved {
		if _, twice := savedItems[string(rec.ID)]; twice {
			t.Errorf("the saved log holds notification %s twice: %+v", rec.ID, saved)
		}
		savedItems[string(rec.ID)] = string(rec.InboxItemID)
	}
	for id, item := range records {
		if got, ok := savedItems[id]; !ok || got != item {
			t.Errorf("saved record of %s names item %q (found %v), want item %s", id, got, ok, item)
		}
	}
	for id, item := range records {
		// Outside quiet hours the inbox names P0, and the record is written with the level the inbox named.
		if rec, ok := recs[id]; !ok || string(rec.InboxItemID) != item || rec.Source != "inbox_needs_you" || rec.Held || rec.DeliveryFailed ||
			rec.PushLevel != w.LevelP0 {
			t.Errorf("record of %s: %+v, want one at P0 that names item %s", id, rec, item)
		}
	}
	// These items are a connector's: the list of all sources carries them (inbox_api.go, sources=all) and the
	// default list goes on leaving them out. Neither carries the alert's bookkeeping.
	all, byDefault := string(alertGet(t, svc, "/api/v1/inbox?sources=all")), string(alertGet(t, svc, "/api/v1/inbox"))
	listed := alertListedIDs(t, all)
	for _, item := range records {
		if !listed[item] {
			t.Errorf("the list of all sources lacks the alerted item %s: %s", item, all)
		}
	}
	if !strings.Contains(all, "Example chat") {
		t.Errorf("the list of all sources does not name the chat: %s", all)
	}
	if shown := alertListedIDs(t, byDefault); len(shown) != 0 {
		t.Errorf("the default list shows a connector's items: %s", byDefault)
	}
	for name, list := range map[string]string{"of all sources": all, "by default": byDefault} {
		if strings.Contains(list, "needs_you_alert") || strings.Contains(list, "sender_external") {
			t.Errorf("the list %s carries the alert's bookkeeping: %s", name, list)
		}
	}

	// A further message inside the quiet time pushes nothing; the chain says the item alerted moments ago.
	collectAlertThings(t, svc, alertThing("dm-1", assistant.KindDM, "101", nil))
	next := storedAlertItem(t, st, "dm-1", alertDecided("101"))
	if mark := next.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSkipped || mark.Reason() != inboxcontext.NeedsYouAlertRecent {
		t.Fatalf("the next message decided %s/%s, want skipped/recent", mark.Outcome(), mark.Reason())
	}
	if entries := alertChainEntries(next); len(entries) != 2 {
		t.Errorf("chain entries %+v, want the alert and the quiet decision", entries)
	}
	if again := hub.alerts(); len(again) != 2 {
		t.Fatalf("a message inside the quiet time pushed: %+v", again)
	}
}

// A push the hub holds back, one no device takes, one the hub does not say where it went, and a request that is
// never answered are written down as what they are: on the item's chain with what is known of the push, and in the
// notifications log's record of the alert, which is found by the id the chain entry names and says the same. None of
// them is written down as sent, and what keeps the next message quiet is what it was (rang).
func TestNeedsYouAlertRecordsWhatTheHubDidWithThePush(t *testing.T) {
	none := 0
	for name, c := range map[string]struct {
		prepare            func(*alertHub)
		outcome            string
		hubSaid            string
		held, failed, rang bool
	}{
		"held by the hub": {func(h *alertHub) { h.result = assistant.NotifyResult{Held: true, Reason: "ln_p1"} }, inboxcontext.NeedsYouAlertHeld, "ln_p1", true, false, false},
		"no device takes it": {func(h *alertHub) { h.result = assistant.NotifyResult{OK: true, Devices: &none, Reason: "no_device"} },
			inboxcontext.NeedsYouAlertNotSent, "no_device", false, false, false},
		"the hub named no devices": {func(h *alertHub) { h.result = assistant.NotifyResult{OK: true} },
			inboxcontext.NeedsYouAlertUnknown, inboxcontext.NeedsYouSaidDevicesUnreported, false, false, true},
		"the hub no longer knows": {func(h *alertHub) { h.result = assistant.NotifyResult{OK: true, Unknown: true} },
			inboxcontext.NeedsYouAlertUnknown, inboxcontext.NeedsYouSaidUnknownAtHub, false, false, true},
		"request never answered": {func(h *alertHub) { h.fail = true }, inboxcontext.NeedsYouAlertUnknown, inboxcontext.NeedsYouSaidUnanswered, false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			st := newDraftServiceMemStore()
			svc, hub := newAlertWiring(t, "on", st)
			c.prepare(hub)
			collectAlertThings(t, svc, alertThing("dm-1", assistant.KindDM, "100", nil))
			it := storedAlertItem(t, st, "dm-1", alertDecided("100"))
			mark, wantID := it.NeedsYouAlert, inboxcontext.NeedsYouAlertID(it.ID, "100")
			if mark.Outcome() != c.outcome || mark.Reason() != inboxcontext.NeedsYouAlertDM || mark.NotificationID() != wantID || mark.AlertedAt().IsZero() == c.rang {
				t.Fatalf("marker %+v, want %s/dm with notification %s and a quiet time started: %v", mark, c.outcome, wantID, c.rang)
			}
			if entries := alertChainEntries(it); len(entries) != 1 || !strings.HasSuffix(entries[0].Detail, " · "+c.hubSaid+" · "+wantID) {
				t.Fatalf("chain entries %+v, want one saying %q and naming %s", entries, c.hubSaid, wantID)
			}
			rec, ok := alertRecords(t, svc)[wantID]
			if !ok || string(rec.InboxItemID) != it.ID || rec.Held != c.held || rec.DeliveryFailed != c.failed || (!c.failed && rec.HeldReason != c.hubSaid) {
				t.Fatalf("notification record %+v (found %v), want item %s held %v failed %v saying %q", rec, ok, it.ID, c.held, c.failed, c.hubSaid)
			}
		})
	}
}

// alertLogWriteFails is the wiring's store with one fault, for one test: while failLog is set, a write of the
// notifications log fails with it and writes nothing. Every other call, and every other setting, goes to the store
// as it is. written counts, by record id, the writes of the log that were asked for, failed or not.
type alertLogWriteFails struct {
	*draftServiceMemStore
	wmu     sync.Mutex
	failLog error
	written map[string]int
}

func (s *alertLogWriteFails) PutSetting(ctx context.Context, key string, v any) error {
	if key != notifylog.LogSettingKey {
		return s.draftServiceMemStore.PutSetting(ctx, key, v)
	}
	var book struct {
		Items []w.NotificationRecord `json:"items"`
	}
	if raw, err := json.Marshal(v); err == nil {
		_ = json.Unmarshal(raw, &book)
	}
	s.wmu.Lock()
	if s.written == nil {
		s.written = map[string]int{}
	}
	for _, rec := range book.Items {
		s.written[string(rec.ID)]++
	}
	err := s.failLog
	s.wmu.Unlock()
	if err != nil {
		return err
	}
	return s.draftServiceMemStore.PutSetting(ctx, key, v)
}

// asked is how many writes of the log carried the record id.
func (s *alertLogWriteFails) asked(id string) int {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.written[id]
}

// The store refuses the write of the notifications log, and of nothing else: the push still goes once and is written
// down as what became of it, the write of its record was asked for and failed, and the item's chain entry names no
// notification id, since the store holds no record to find by it, and says that the record is not confirmed as
// saved. A round with the same messages asks for nothing again. With the write taken, the same alert names its
// record and the store holds it.
func TestNeedsYouAlertWhoseRecordTheStoreDidNotTake(t *testing.T) {
	for name, failLog := range map[string]error{"the write is taken": nil, "the write fails": errors.New("transient notifications write failure")} {
		t.Run(name, func(t *testing.T) {
			st := &alertLogWriteFails{draftServiceMemStore: newDraftServiceMemStore(), failLog: failLog}
			svc, hub := newAlertWiring(t, "on", st)
			collectAlertThings(t, svc, alertThing("dm-1", assistant.KindDM, "100", nil))
			it := storedAlertItem(t, st.draftServiceMemStore, "dm-1", alertDecided("100"))
			wantID := inboxcontext.NeedsYouAlertID(it.ID, "100")
			if mark := it.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSent || mark.Reason() != inboxcontext.NeedsYouAlertDM || mark.AlertedAt().IsZero() {
				t.Fatalf("marker %+v, want sent/dm with a quiet time started: the push went whatever became of its record", mark)
			}
			if st.asked(wantID) == 0 {
				t.Fatal("no write of the notifications log carried the alert's record: the case proves nothing of a write that fails")
			}
			entries, saved := alertChainEntries(it), savedAlertRecords(t, st.draftServiceMemStore)
			if failLog == nil {
				if len(entries) != 1 || !strings.HasSuffix(entries[0].Detail, " · "+wantID) || strings.Contains(entries[0].Detail, "not confirmed as saved") {
					t.Fatalf("chain entries %+v, want one naming %s", entries, wantID)
				}
				if len(saved) != 1 || string(saved[0].ID) != wantID || string(saved[0].InboxItemID) != it.ID {
					t.Fatalf("the store holds %+v, want the alert's record naming item %s", saved, it.ID)
				}
			} else {
				if len(entries) != 1 || strings.Contains(entries[0].Detail, wantID) || !strings.HasSuffix(entries[0].Detail, " · Notification record not confirmed as saved") {
					t.Fatalf("chain entries %+v, want one that names no notification and says the record is not confirmed as saved", entries)
				}
				if len(saved) != 0 {
					t.Fatalf("the store holds %+v, want no record: its write failed", saved)
				}
			}
			collectAlertThings(t, svc, alertThing("dm-1", assistant.KindDM, "100", nil))
			if alerts := hub.alerts(); len(alerts) != 1 {
				t.Fatalf("%d pushes, want the one: a round with the same messages asks for no second push", len(alerts))
			}
		})
	}
}

// In record mode the decisions are written and nobody is alerted. What a connector says of the newest message's
// sender reaches the item with that message, and only what it says: a direct chat with an outside sender stays
// quiet, a group mention is not judged by its last speaker, and a later message that says nothing leaves the sender
// not known, whatever the message before it said. A Feishu direct chat whose sender is not known is written down as
// that: not as one that would have alerted, and not as an outside sender's.
func TestNeedsYouAlertRecordModeAndTheConnectorsWordOnTheSender(t *testing.T) {
	st := newDraftServiceMemStore()
	svc, hub := newAlertWiring(t, "record", st)
	outside, colleague := true, false
	notKnown := func(thing *connector.InboxThing) { thing.SenderExternal, thing.Messages = nil, nil }
	collectAlertThings(t, svc,
		alertThing("outside", assistant.KindDM, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &outside }),
		alertThing("colleague", assistant.KindDM, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &colleague }),
		alertThing("unknown", assistant.KindDM, "100", notKnown),
		alertThing("mention", assistant.KindMention, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &outside }),
	)
	withWord := map[string]string{} // thread → id of an item stored with the connector's word on its sender and a marker
	for thread, want := range map[string]struct {
		outcome, reason string
		external        *bool
	}{
		"outside":   {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertExternal, &outside},
		"colleague": {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertDM, &colleague},
		"unknown":   {inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertSenderUnknown, nil},
		"mention":   {inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention, &outside},
	} {
		it := storedAlertItem(t, st, thread, alertDecided("100"))
		if mark := it.NeedsYouAlert; mark.Outcome() != want.outcome || mark.Reason() != want.reason || mark.NotificationID() != "" {
			t.Errorf("%s: decided %+v, want %s/%s without a notification", thread, mark, want.outcome, want.reason)
		}
		if got := it.SenderExternal; (got == nil) != (want.external == nil) || got != nil && *got != *want.external {
			t.Errorf("%s: the item holds sender_external %v, want %v", thread, got, want.external)
		}
		if entries := alertChainEntries(it); len(entries) != 1 || entries[0].Text == "" || entries[0].Detail == "" || entries[0].Via != assistant.ViaAssistant {
			t.Errorf("%s: chain entries %+v, want one with text and reason", thread, entries)
		}
		if it.SenderExternal != nil && it.NeedsYouAlert != nil {
			withWord[thread] = it.ID
		}
	}

	// The list of all sources carries these items without the alert's bookkeeping, and here the check has something
	// to catch: the store holds a marker and the connector's word on the sender for each of them (read above), so a
	// list that forgot to leave either out would show its key. Leaving out what is empty would not hide it.
	if len(withWord) != 3 {
		t.Fatalf("items stored with the connector's word and a marker: %v, want the three the connector spoke of", withWord)
	}
	listed := alertListedItems(t, string(alertGet(t, svc, "/api/v1/inbox?sources=all")))
	for thread, id := range withWord {
		keys, ok := listed[id]
		if !ok {
			t.Errorf("%s: the list of all sources lacks item %s", thread, id)
			continue
		}
		for _, key := range []string{"sender_external", "alert_messages", "needs_you_alert"} {
			if _, has := keys[key]; has {
				t.Errorf("%s: the listed item %s carries %q: %s", thread, id, key, keys[key])
			}
		}
	}
	// The outside contact's chat moves on with a message the connector says nothing of: the word on the message
	// before is not kept, so the sender is not known, and the chat is not called an outside one for it.
	collectAlertThings(t, svc, alertThing("outside", assistant.KindDM, "101", notKnown))
	next := storedAlertItem(t, st, "outside", alertDecided("101"))
	if next.SenderExternal != nil {
		t.Errorf("the item kept the word on the message before: %v", *next.SenderExternal)
	}
	if mark := next.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSkipped || mark.Reason() != inboxcontext.NeedsYouAlertSenderUnknown {
		t.Errorf("a message whose sender is not known decided %s/%s, want skipped/sender_unknown", mark.Outcome(), mark.Reason())
	}
	if pushes := hub.alerts(); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}
	if recs := alertRecords(t, svc); len(recs) != 0 {
		t.Fatalf("record mode wrote notification records %+v", recs)
	}
}

// Off (the default) decides nothing, writes nothing and asks for no push. The assistant runs in a synctest bubble
// with a store of its own. synctest.Wait returns once every other goroutine in the bubble has exited or is blocked,
// so a pass, had the round started one, has run by then. A timer may still fire after that, so what was stored and
// pushed is read once more after the bubble has ended, when every goroutine in it has exited: nothing was written
// late either: no marker, no chain entry, no saved notification record, no push. Outside the bubble only the
// store's and the hub's own memory is read, under their locks.
func TestNeedsYouAlertOffByDefault(t *testing.T) {
	t.Setenv(inboxcontext.NeedsYouAlertEnv, "")
	t.Setenv(inboxcontext.NeedsYouAlertQuietEnv, "")
	st := newDraftServiceMemStore()
	var hub *alertHub
	undecided := func(t *testing.T, when string) { // t is the test that calls it: the bubble has its own
		t.Helper()
		waited, ok := readAlertItem(st, "waited")
		if !ok {
			t.Fatalf("%s: the item that came in is not stored", when)
		}
		if waited.NeedsYouAlert != nil || len(alertChainEntries(waited)) != 0 || len(hub.alerts()) != 0 {
			t.Fatalf("%s: off decided %+v, wrote %+v, pushed %+v", when, waited.NeedsYouAlert, alertChainEntries(waited), hub.alerts())
		}
		if recs := savedAlertRecords(t, st); len(recs) != 0 {
			t.Fatalf("%s: off saved notification records %+v", when, recs)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		var off *assistant.Service
		off, hub = startAlertWiring(t, st)
		collectAlertThings(t, off, alertThing("waited", assistant.KindDM, "100", nil))
		synctest.Wait()
		undecided(t, "once the round's goroutines have run")
		if recs := alertRecords(t, off); len(recs) != 0 {
			t.Fatalf("off wrote notification records %+v", recs)
		}
	})
	undecided(t, "after every goroutine of the assistant has exited")
}

// A restart alerts nobody for what was already there: with the alert switched on over the same store, the item that
// came in while it was off is written down as old, an item decided before stays as it was, and only what comes in
// afterwards rings.
func TestNeedsYouAlertQuietAfterARestart(t *testing.T) {
	st := newDraftServiceMemStore()
	off, _ := newAlertWiring(t, "", st)
	collectAlertThings(t, off, alertThing("waited", assistant.KindDM, "100", nil))
	waited := storedAlertItem(t, st, "waited", func(assistant.InboxItem) bool { return true })
	if waited.NeedsYouAlert != nil || len(alertChainEntries(waited)) != 0 {
		t.Fatalf("off decided %+v, wrote %+v", waited.NeedsYouAlert, alertChainEntries(waited))
	}

	// Each process below starts after what came in before it: once the clock reads later than those arrivals.
	alertClockPast(t, waited.ArrivedAt, waited.UpdatedAt)
	recorded, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, recorded, alertThing("decided", assistant.KindDM, "100", nil))
	decided := storedAlertItem(t, st, "decided", alertDecided("100"))
	if mark := decided.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertRecorded {
		t.Fatalf("decided: %+v, want recorded before the restart", mark)
	}

	alertClockPast(t, waited.ArrivedAt, waited.UpdatedAt, decided.ArrivedAt, decided.UpdatedAt)
	on, hub := newAlertWiring(t, "on", st)
	collectAlertThings(t, on, alertThing("new", assistant.KindDM, "100", nil))
	if mark := storedAlertItem(t, st, "new", alertDecided("100")).NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSent || mark.Reason() != inboxcontext.NeedsYouAlertDM {
		t.Fatalf("new: decided %s/%s, want sent/dm", mark.Outcome(), mark.Reason())
	}
	if mark := storedAlertItem(t, st, "waited", alertDecided("100")).NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSkipped || mark.Reason() != inboxcontext.NeedsYouAlertOld {
		t.Fatalf("waited: decided %s/%s, want skipped/old", mark.Outcome(), mark.Reason())
	}
	again := storedAlertItem(t, st, "decided", alertDecided("100"))
	if mark := again.NeedsYouAlert; !mark.At().Equal(decided.NeedsYouAlert.At()) || mark.Outcome() != inboxcontext.NeedsYouAlertRecorded || len(alertChainEntries(again)) != 1 {
		t.Errorf("decided: decided again after the restart: %+v, entries %+v", mark, alertChainEntries(again))
	}
	if pushes := hub.alerts(); len(pushes) != 1 || !strings.HasSuffix(pushes[0].Link, "/"+storedAlertItem(t, st, "new", alertDecided("100")).ID) {
		t.Fatalf("a restart pushed %+v, want the new item alone", pushes)
	}
}

// alertPost sends body to path as the owner's app does.
func alertPost(t *testing.T, svc *assistant.Service, path, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s: HTTP %d %s", path, rec.Code, rec.Body.String())
	}
}

// seedAlertItem stores a sorted "Needs you" chat item as a round leaves it, before the assistant starts: the kind as
// the connector wrote it, messages up to 100, and an arrival after the assistant's start, so it is not written down
// as something that waited from before.
func seedAlertItem(t *testing.T, st *draftServiceMemStore, thread, kind string, change func(*assistant.InboxItem)) {
	t.Helper()
	now := time.Now().UTC()
	it := &assistant.InboxItem{ID: "larkx:" + thread, Source: "larkx", Kind: kind, Title: "Example chat", Sender: "Example Sender",
		Preview: "hello", Count: 1, StartedAt: now, UpdatedAt: now, Tier: assistant.TierAction, Last: "100", TriagedAt: "100",
		ArrivedOf: "100", ArrivedAt: now.Add(time.Hour),
		Connector: &assistant.InboxConnector{Thread: thread, Tags: []connector.Tag{
			{Key: connector.TagSender, Value: "sender-" + thread}, {Key: connector.TagChat, Value: "chat-" + thread}}}}
	if change != nil {
		change(it)
	}
	seedInboxItem(t, st, it)
}

// Inside the owner's quiet hours the alert names no level, so the rules every other push follows there decide;
// outside them it is P0 (TestNeedsYouAlertRingsThroughTheAssistantsPushEntry). The push is still asked for, at the
// level those rules give it, and it opens the item. Its record in the notifications log names the same item and
// carries the level the inbox named, which is none: not the level the hub was asked for.
func TestNeedsYouAlertNamesNoP0InsideQuietHours(t *testing.T) {
	st := newDraftServiceMemStore()
	now := time.Now().UTC()
	window := now.Add(-2*time.Hour).Format("15:04") + "-" + now.Add(2*time.Hour).Format("15:04")
	if err := st.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{Timezone: "UTC", TodosV2QuietHours: window}); err != nil {
		t.Fatal(err)
	}
	svc, hub := newAlertWiring(t, "on", st)
	collectAlertThings(t, svc, alertThing("dm-quiet", assistant.KindDM, "100", nil))
	it := storedAlertItem(t, st, "dm-quiet", alertDecided("100"))
	if mark := it.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSent || mark.Reason() != inboxcontext.NeedsYouAlertDM {
		t.Fatalf("decided %s/%s, want sent/dm: quiet hours change the level, not the decision", mark.Outcome(), mark.Reason())
	}
	pushes := hub.alerts()
	if len(pushes) != 1 || pushes[0].Level == w.LevelP0 {
		t.Fatalf("pushes %+v, want one that is not P0 inside quiet hours (%s UTC)", pushes, window)
	}
	// Two levels, told apart. The inbox names none inside quiet hours. The push entry takes the notification by
	// value and its quiet-hours rule holds a push that is not P0 to P2 (one with no level counts as P1), so P2 is what
	// the hub is asked for.
	if pushes[0].Level != w.LevelP2 {
		t.Fatalf("the hub was asked for level %q, want %q: the quiet-hours rule's cap on a push the inbox gave no level", pushes[0].Level, w.LevelP2)
	}
	// The push opens the item, and the record below names that same item: both ends agree on which one it is.
	if pushes[0].Link != "/inbox/"+it.ID || !w.PushLinkOK(pushes[0].Link) {
		t.Fatalf("the push's link is %q, want one that opens item %s", pushes[0].Link, it.ID)
	}
	// The record is written from what the inbox named, so it has no level: the push entry's cap does not come back
	// to the caller. The notifications log fills a level in later only from a delivery receipt, and none came here.
	rec, ok := alertRecords(t, svc)[pushes[0].ID]
	if !ok || rec.PushLevel != "" || string(rec.InboxItemID) != it.ID || rec.Source != "inbox_needs_you" || rec.Held || rec.DeliveryFailed {
		t.Fatalf("notification record %+v (found %v), want one with no level named, for item %s, neither held nor failed", rec, ok, it.ID)
	}
}

// What the pass reads of an item is the item's own state. A message that joins an item its processing conversation
// takes new messages for is decided once, whatever tier the item had: a mention on one the conversation concluded as
// FYI, a direct message on one it is still working on. Group talk on such an item and an FYI item no conversation
// holds are left as they were. The reply a connector reported for the newest message keeps the item quiet, and a
// reaction does not.
func TestNeedsYouAlertReadsTheItemsConversationAndOwnerReply(t *testing.T) {
	st := newDraftServiceMemStore()
	before := time.Now().Add(-time.Hour).UTC()
	// The item's earlier messages (up to 100) were decided before; 101 is the message that just joined.
	joined := func(it *assistant.InboxItem) {
		it.Last, it.TriagedAt, it.ArrivedOf = "101", "101", "101"
		// The marker as the store holds it: this package builds none, the inbox reads it back from what it stored.
		stored := `{"of":"100","reason":"group_no_mention","outcome":"skipped","at":"` + before.Format(time.RFC3339Nano) + `"}`
		it.NeedsYouAlert = new(inboxcontext.NeedsYouAlertMark)
		if err := json.Unmarshal([]byte(stored), it.NeedsYouAlert); err != nil {
			t.Fatalf("the stored marker %s: %v", stored, err)
		}
	}
	concluded := func(it *assistant.InboxItem) {
		joined(it)
		it.Tier = assistant.TierFYI
		it.Agent = &assistant.InboxAgent{State: assistant.AgentSkipped, MachineID: "server", SessionID: "s-" + it.ID}
		it.Handling = &assistant.InboxHandling{Owner: assistant.HandlingOwner, State: assistant.HandlingDone, MachineID: "server", SessionID: "s-" + it.ID}
		it.Suggestion = &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestConclusion, Text: "Nothing to do"}
		it.SuggestSeq = 1
	}
	seedAlertItem(t, st, "concluded-mention", assistant.KindMention, concluded)
	seedAlertItem(t, st, "working-dm", assistant.KindDM, func(it *assistant.InboxItem) {
		joined(it)
		colleague := false
		it.SenderExternal = &colleague // the message that joined is one the connector confirmed as a colleague's
		_, it.AlertMessages = inboxcontext.NeedsYouAlertSenders(nil, []connectorwire.ThingMessage{{ID: "m-joined", SenderKind: connectorwire.ThingSenderColleague}})
		it.Agent = &assistant.InboxAgent{State: assistant.AgentRunning, MachineID: "server", SessionID: "s-working"}
		it.Handling = &assistant.InboxHandling{Owner: assistant.HandlingOwner, State: assistant.HandlingLooking, MachineID: "server", SessionID: "s-working"}
	})
	seedAlertItem(t, st, "concluded-group", assistant.KindGroup, concluded)
	seedAlertItem(t, st, "fyi-mention", assistant.KindMention, func(it *assistant.InboxItem) {
		joined(it)
		it.Tier = assistant.TierFYI
	})
	seedAlertItem(t, st, "answered", assistant.KindMention, func(it *assistant.InboxItem) {
		it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReply, Text: "On it", Position: "101"}
	})
	seedAlertItem(t, st, "reacted", assistant.KindMention, func(it *assistant.InboxItem) {
		it.OwnerResponse = &connectorwire.OwnerResponse{Kind: connectorwire.OwnerResponseReaction, Reaction: "OK", Position: "reaction:m1:OK"}
	})

	svc, hub := newAlertWiring(t, "record", st)
	collectAlertThings(t, svc, alertThing("trigger", assistant.KindDM, "100", nil)) // a change starts a pass over every item
	storedAlertItem(t, st, "trigger", alertDecided("100"))

	for thread, want := range map[string]struct{ of, outcome, reason string }{
		"concluded-mention": {"101", inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention},
		"working-dm":        {"101", inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertDM},
		"answered":          {"100", inboxcontext.NeedsYouAlertSkipped, inboxcontext.NeedsYouAlertReplied},
		"reacted":           {"100", inboxcontext.NeedsYouAlertRecorded, inboxcontext.NeedsYouAlertMention},
	} {
		it := storedAlertItem(t, st, thread, alertDecided(want.of))
		if mark := it.NeedsYouAlert; mark.Outcome() != want.outcome || mark.Reason() != want.reason || mark.NotificationID() != "" {
			t.Errorf("%s: decided %+v, want %s/%s", thread, mark, want.outcome, want.reason)
		}
		if entries := alertChainEntries(it); len(entries) != 1 || entries[0].Detail == "" {
			t.Errorf("%s: chain entries %+v, want one that says why", thread, entries)
		}
	}
	// The pass that decided the four above went over these two as well.
	for _, thread := range []string{"concluded-group", "fyi-mention"} {
		it := storedAlertItem(t, st, thread, func(assistant.InboxItem) bool { return true })
		if mark := it.NeedsYouAlert; mark == nil || mark.Of() != "100" || !mark.At().Equal(before) || len(alertChainEntries(it)) != 0 {
			t.Errorf("%s: decided again (%+v, entries %+v), want it left as it was", thread, mark, alertChainEntries(it))
		}
	}
	if pushes := hub.alerts(); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}
}

// The item keeps its own copy of what a connector said of the sender: the round's value changing afterwards does not
// reach an item already taken in, however the item is saved again.
func TestNeedsYouAlertItemKeepsItsOwnWordOnTheSender(t *testing.T) {
	st := newDraftServiceMemStore()
	svc, _ := newAlertWiring(t, "record", st)
	outside := true
	collectAlertThings(t, svc, alertThing("outside", assistant.KindDM, "100", func(thing *connector.InboxThing) { thing.SenderExternal = &outside }))
	it := storedAlertItem(t, st, "outside", alertDecided("100"))
	if mark := it.NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSkipped || mark.Reason() != inboxcontext.NeedsYouAlertExternal {
		t.Fatalf("decided %s/%s, want skipped/external", mark.Outcome(), mark.Reason())
	}

	outside = false // the caller's value, after the round was taken in
	alertPost(t, svc, "/api/v1/inbox/"+it.ID+"/done", `{"done":true}`)
	filed := storedAlertItem(t, st, "outside", func(it assistant.InboxItem) bool { return it.DoneAt != nil })
	if filed.SenderExternal == nil || !*filed.SenderExternal {
		t.Fatalf("the item saved again holds sender_external %v, want the true it was taken in with", filed.SenderExternal)
	}
}
