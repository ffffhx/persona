package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests take a queued needs-you alert through the assistant's real outbox: the push is asked for while the hub
// is away and kept, the hub comes back, the outbox hands the push over, and the hub's answer is written into the
// alert's item. Nothing here settles the notifications log or starts a pass by hand. What a store's answer does to
// an answer the log still holds (a row that failed, no store, a save tried again a minute later) is tested on the
// book itself (inbox/ledger). Every id, chat and answer is made up.

// alertBusHub is a hub on the bus that is away until up is set: dials are refused. Once there it is an older hub,
// which knows no outbox hand-over, so each kept push reaches it as its own notify request, and it answers each as
// taken by one device.
type alertBusHub struct {
	srv *httptest.Server
	up  atomic.Bool
	mu  sync.Mutex
	ids []string // the ids of the pushes it took, in order
}

func newAlertBusHub(t *testing.T) *alertBusHub {
	h := &alertBusHub{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !h.up.Load() {
			http.Error(rw, "away", http.StatusServiceUnavailable)
			return
		}
		ws, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		p := rpc.New("h", conn)
		p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case w.MethodHello, w.MethodSnapshot:
				return map[string]any{}, nil
			case w.MethodNotify:
				var n assistant.NotifyRequest
				if err := json.Unmarshal(params, &n); err != nil {
					return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
				}
				h.mu.Lock()
				h.ids = append(h.ids, n.Notification.ID)
				h.mu.Unlock()
				return json.RawMessage(`{"ok":true,"devices":1}`), nil
			case w.MethodOutbox:
				return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown method " + method}
			}
			return nil, &rpc.Error{Code: "not_found", Message: method}
		}
		p.OnEvent = func(string, json.RawMessage) {}
		_ = p.Serve(r.Context(), conn)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

// took is the ids of the pushes the hub took so far, in order.
func (h *alertBusHub) took() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ids)
}

// alertOutbox is the outbox's store in memory.
type alertOutbox struct{ platformtest.Outbox }

func (o *alertOutbox) OutboxAdd(_ context.Context, it db.OutboxItem, keep int, staleBefore time.Time) error {
	return o.Add(it, "broadcast", keep, staleBefore)
}

// alertRowStore is the in-memory store, counting the inbox rows it took after the seeding. It takes none for the item
// named down.
type alertRowStore struct {
	*draftServiceMemStore
	rmu    sync.Mutex
	down   string
	writes map[string]int
}

func newAlertRowStore() *alertRowStore {
	return &alertRowStore{draftServiceMemStore: newDraftServiceMemStore(), writes: map[string]int{}}
}

func (s *alertRowStore) PutInboxItem(ctx context.Context, id string, data []byte, at time.Time, doneAt *time.Time) error {
	s.rmu.Lock()
	down := id == s.down
	if !down {
		s.writes[id]++
	}
	s.rmu.Unlock()
	if down {
		return errors.New("the database is down")
	}
	return s.draftServiceMemStore.PutInboxItem(ctx, id, data, at, doneAt)
}

// wrote is how many times the store took the row of thread's item since the seeding.
func (s *alertRowStore) wrote(thread string) int {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	return s.writes["larkx:"+thread]
}

// alertColleagueWrote makes a seeded direct chat one a confirmed colleague wrote its newest message in: a pass that
// decides the inbox would decide it.
func alertColleagueWrote(it *assistant.InboxItem) {
	colleague := false
	it.SenderExternal, it.AlertMessages = it.AlertMessages.With(&colleague, []connectorwire.ThingMessage{
		{ID: "m-100", SenderID: "sender-" + it.Connector.Thread, SenderKind: connectorwire.ThingSenderColleague}})
}

// seedQueuedAlerts stores, before the assistant starts, a direct chat per thread whose alert was asked for and kept:
// each item's marker holds the queued entry and the notifications log the alert's record. It returns the alerts'
// notification ids, in the threads' order.
func seedQueuedAlerts(t *testing.T, st *alertRowStore, threads ...string) (ids []string) {
	t.Helper()
	now := time.Now().UTC()
	stamp, _ := json.Marshal(now)
	var saved struct {
		Items []w.NotificationRecord `json:"items"`
	}
	for _, thread := range threads {
		item := "larkx:" + thread
		id := inboxcontext.NeedsYouAlertID(item, "100")
		entry := `{"id":"a1","of":"100","at":` + string(stamp) + `,"outcome":"queued","reason":"dm","notification_id":"` + id + `","push_id":"` + id + `","text":"Alert queued"}`
		raw := `{"of":"100","reason":"dm","outcome":"queued","notification_id":"` + id + `","at":` + string(stamp) + `,"log_seq":1,"log":[` + entry + `]}`
		seedAlertItem(t, st.draftServiceMemStore, thread, assistant.KindDM, func(it *assistant.InboxItem) {
			alertColleagueWrote(it)
			it.NeedsYouAlert = new(inboxcontext.NeedsYouAlertMark)
			if err := json.Unmarshal([]byte(raw), it.NeedsYouAlert); err != nil {
				t.Fatalf("build the queued marker of %s: %v", thread, err)
			}
		})
		saved.Items = append(saved.Items, w.NotificationRecord{ID: w.NotificationID(id), Kind: w.NotificationKindNotifyUser,
			Source: "inbox_needs_you", Title: "Needs you: Example chat", At: now, InboxItemID: w.ExternalInboxItemID(item)})
		ids = append(ids, id)
	}
	if err := st.PutSetting(t.Context(), notifylog.LogSettingKey, saved); err != nil {
		t.Fatalf("seed the notifications log: %v", err)
	}
	return ids
}

// startAlertOutbox is an assistant whose alert is on, reaching h over the bus with its outbox in front: a push asked
// for while h is away is kept in out and handed over once h is back. The inbox has read st.
func startAlertOutbox(t *testing.T, h *alertBusHub, st *alertRowStore) (*assistant.BusHub, *alertOutbox) {
	t.Helper()
	t.Setenv(inboxcontext.NeedsYouAlertEnv, inboxcontext.NeedsYouAlertModeOn)
	t.Setenv(inboxcontext.NeedsYouAlertQuietEnv, "")
	out, logf := &alertOutbox{}, func(string, ...any) {}
	b := assistant.NewBusHub(assistant.BusOptions{Hub: h.srv.URL, Token: "jb_x", Logf: logf, Backoff: 20 * time.Millisecond, Outbox: out})
	svc := assistant.New(assistant.Options{Hub: b, Store: func() assistant.Store { return st }, Logf: logf})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-served
	})
	alertGet(t, svc, "/api/v1/inbox") // the inbox reads its store: no pass runs before it has
	return b, out
}

// queueAlertPush asks for the alert's push while the hub is away, as the pass that decided the item did.
func queueAlertPush(t *testing.T, b *assistant.BusHub, id string) {
	t.Helper()
	res, err := b.NotifyRequest(t.Context(), assistant.NotifyRequest{Notification: assistant.Notification{ID: id, Kind: w.NotifyPush, Title: "Needs you: Example chat"}})
	if err != nil || !res.Queued {
		t.Fatalf("the alert's push with the hub away = %+v, %v, want it queued", res, err)
	}
}

// alertLaterEntries counts the later entries the stored item of thread keeps under the alert's notification id.
func alertLaterEntries(st *alertRowStore, thread, id string) int {
	it, _ := readAlertItem(st.draftServiceMemStore, thread)
	raw, _ := json.Marshal(it.NeedsYouAlert)
	return strings.Count(string(raw), `"outcome":"later_sent","reason":"dm","notification_id":"`+id+`","push_id":"`+id+`"`)
}

// alertWait waits until done says so.
func alertWait(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// alertHolds fails the test when broken names something within the window. A pass that should not have run leaves
// what it did in memory at once, so the window is long after such a pass would have ended; it is a wait, not a proof
// that nothing is still running (the assistant's own test settles that with every goroutine at rest).
func alertHolds(t *testing.T, broken func() string) {
	t.Helper()
	deadline := time.NewTimer(300 * time.Millisecond)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if what := broken(); what != "" {
			t.Fatal(what)
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			return
		}
	}
}

// alertWaitingDecided says what a deciding pass left on the item that waits to be decided, "" when it was left alone.
func alertWaitingDecided(st *alertRowStore) string {
	if it, ok := readAlertItem(st.draftServiceMemStore, "waiting"); !ok || it.NeedsYouAlert != nil || st.wrote("waiting") != 0 {
		return "a deciding pass ran beside the outbox's: the waiting item was decided or its row written"
	}
	return ""
}

// The alert's push is kept while the hub is away. The hub comes back and takes it: the outbox is emptied, and the
// item's row is stored once with one later entry under the queued alert's notification id. The hub took that one
// push and no other, and the item beside it that waits to be decided is left alone, so no deciding pass wrote the
// entry in the outbox's stead and the save's own announcement started none.
func TestTheOutboxWritesAQueuedNeedsYouAlertsAnswerOnce(t *testing.T) {
	h, st := newAlertBusHub(t), newAlertRowStore()
	id := seedQueuedAlerts(t, st, "first")[0]
	seedAlertItem(t, st.draftServiceMemStore, "waiting", assistant.KindDM, alertColleagueWrote)
	b, out := startAlertOutbox(t, h, st)
	if what := alertWaitingDecided(st); what != "" {
		t.Fatalf("premise, before any push: %s", what)
	}
	queueAlertPush(t, b, id)
	if kept, took := out.Len(), h.took(); kept != 1 || len(took) != 0 {
		t.Fatalf("with the hub away the outbox keeps %d and the hub took %v, want the one push kept and none taken", kept, took)
	}

	h.up.Store(true)
	alertWait(t, "the hand-over to empty the outbox and the item's row to be stored with the later entry", func() bool {
		return out.Len() == 0 && alertLaterEntries(st, "first", id) == 1
	})
	alertHolds(t, func() string {
		if writes, later := st.wrote("first"), alertLaterEntries(st, "first", id); writes != 1 || later != 1 {
			return fmt.Sprintf("the item's row was written %d times with %d later entries, want one row with one", writes, later)
		}
		if took := h.took(); !slices.Equal(took, []string{id}) {
			return "the hub took " + strings.Join(took, ", ") + ", want one push, the queued alert's"
		}
		return alertWaitingDecided(st)
	})
}

// Two alerts' pushes are kept while the hub is away, and the store takes the row of one item only. The hub comes
// back and takes each push once: the item whose row the store took is stored once with its later entry, nothing is
// stored for the other, neither push is asked for again, and the waiting item is left alone.
func TestTheOutboxWritesOnlyTheQueuedNeedsYouAlertAnswerWhoseRowIsStored(t *testing.T) {
	h, st := newAlertBusHub(t), newAlertRowStore()
	ids := seedQueuedAlerts(t, st, "first", "second")
	seedAlertItem(t, st.draftServiceMemStore, "waiting", assistant.KindDM, alertColleagueWrote)
	st.down = "larkx:second"
	b, out := startAlertOutbox(t, h, st)
	queueAlertPush(t, b, ids[0])
	queueAlertPush(t, b, ids[1])
	if kept := out.Len(); kept != 2 {
		t.Fatalf("with the hub away the outbox keeps %d, want both pushes", kept)
	}

	h.up.Store(true)
	alertWait(t, "the hand-over to empty the outbox and the first item's row to be stored with the later entry", func() bool {
		return out.Len() == 0 && len(h.took()) == 2 && alertLaterEntries(st, "first", ids[0]) == 1
	})
	alertHolds(t, func() string {
		if st.wrote("first") != 1 || alertLaterEntries(st, "first", ids[0]) != 1 {
			return "the first item's row: want it stored once with one later entry"
		}
		if st.wrote("second") != 0 || alertLaterEntries(st, "second", ids[1]) != 0 {
			return "the second item's row: want nothing stored for the row the store did not take"
		}
		if took := h.took(); len(took) != 2 || !slices.Contains(took, ids[0]) || !slices.Contains(took, ids[1]) {
			return "the hub took " + strings.Join(took, ", ") + ", want each queued alert's push once"
		}
		return alertWaitingDecided(st)
	})
}
