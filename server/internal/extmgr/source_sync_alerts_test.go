package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/mailwire"
)

func TestSourceSyncNoticePostgresRestart(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, cleanup, err := dbtest.Own(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	ctx := t.Context()
	now := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)
	mail := &healthTestMail{pagedMail: &pagedMail{}, inboxErr: mailwire.ErrLoginRefused}
	start := func() (*Manager, *db.DB) {
		t.Helper()
		st, err := db.Open(ctx, url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		h := newBrokenMailHub(t, mail)
		h.store, h.sourceSyncNow = st, func() time.Time { return now }
		select {
		case <-h.started:
		default:
			close(h.started)
		}
		return h, st
	}
	queue := func(h *Manager) {
		t.Helper()
		if err := h.QueueSourceSyncNotices(ctx, now, func(n connectorwire.SyncNotice) assistantwire.Notification {
			return assistantwire.Notification{ID: n.ID(), Kind: assistantwire.NotifyPush, Level: string(n.Level), Body: "Mail sync"}
		}); err != nil {
			t.Fatal(err)
		}
	}
	items := func(st *db.DB) []db.OutboxItem {
		t.Helper()
		got, err := st.OutboxItems(ctx, 20)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	h, st := start()
	h.readInbox(ctx, roundFull)
	queue(h)
	queued := items(st)
	if len(queued) != 1 || !strings.Contains(string(queued[0].Body), `"level":"P0"`) || strings.Contains(string(queued[0].Body), "example.com") {
		t.Fatalf("first notification = %v", queued)
	}
	restarted, nextStore := start()
	queue(restarted)
	if got := items(nextStore); len(got) != 1 || got[0].ID != queued[0].ID {
		t.Fatalf("restart duplicated the pending push: %v", got)
	}
	mail.inboxErr = nil
	now = now.Add(time.Minute)
	restarted.readInbox(ctx, roundFull)
	health, err := restarted.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if valid := connectorwire.SyncNotices(health, now, false); len(valid) != 0 {
		t.Fatalf("recovered notice is still current: %v", valid)
	}
	if err := nextStore.OutboxDropSourcePushes(ctx, connectorwire.SyncNoticePrefix, now, nil); err != nil {
		t.Fatal(err)
	}
	mail.inboxErr = mailwire.ErrLoginRefused
	now = now.Add(time.Hour)
	restarted.readInbox(ctx, roundFull)
	queue(restarted)
	if got := items(nextStore); len(got) != 0 {
		t.Fatalf("cooldown did not survive recovery: %v", got)
	}
	now = now.Add(11 * time.Hour)
	queue(restarted)
	if got := items(nextStore); len(got) != 2 {
		t.Fatalf("after cooldown, new incident should queue P1 and P0: %v", got)
	}
}

func TestSourceSyncMailCriticalEntryIsTheInboxPage(t *testing.T) {
	at := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)
	for _, entry := range []bool{false, true} {
		t.Run(map[bool]string{false: "other-folder", true: "inbox"}[entry], func(t *testing.T) {
			mail := &healthTestMail{pagedMail: &pagedMail{}}
			if entry {
				mail.inboxErr = context.DeadlineExceeded
			} else {
				mail.foldersErr = context.DeadlineExceeded
			}
			h := newBrokenMailHub(t, mail)
			h.store = newMemStore()
			now := at
			h.sourceSyncNow = func() time.Time { return now }
			for _, after := range []time.Duration{0, 6 * time.Minute, 12 * time.Minute} {
				now = at.Add(after)
				h.readInbox(t.Context(), roundFull)
			}
			var state mailSyncState
			if _, err := h.store.Setting(t.Context(), mailSyncHealthKey, &state); err != nil {
				t.Fatal(err)
			}
			var p0 bool
			for _, n := range connectorwire.SyncNotices(h.mailIncidents(state), at.Add(24*time.Hour), true) {
				p0 = p0 || n.Level == connectorwire.SyncNoticeUrgent
			}
			if p0 != entry {
				t.Fatalf("P0 = %v, want %v", p0, entry)
			}
			if err := h.connectors.SetFeed("mail", connector.FeedInbox, false); err != nil {
				t.Fatal(err)
			}
			if got := connectorwire.SyncNotices(h.mailIncidents(state), at.Add(25*time.Hour), true); len(got) != 0 {
				t.Fatalf("disabled feed issued a push: %v", got)
			}
		})
	}
}

func TestSourceSyncMailOverlappingStagesAcrossRestarts(t *testing.T) {
	st := newMemStore()
	mail := &healthTestMail{pagedMail: &pagedMail{}}
	h := newBrokenMailHub(t, mail)
	h.store = st
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	state := func() mailSyncState {
		t.Helper()
		var saved mailSyncState
		if _, err := st.Setting(t.Context(), mailSyncHealthKey, &saved); err != nil {
			t.Fatal(err)
		}
		return saved
	}
	observe := func(stage connectorwire.SyncStage, elapsed time.Duration, code connectorwire.SyncReadCode) {
		t.Helper()
		h.sourceSyncNow = func() time.Time { return at.Add(elapsed) }
		round := h.startMailSync(0)
		round.note(stage, mailwire.MailAccountID("example"), code)
		if got := h.saveMailSync(t.Context(), round); got == nil {
			t.Fatal("health was not persisted")
		}
	}
	observe(connectorwire.SyncInboxAccount, 0, connectorwire.SyncReadFailed)
	initial := state()
	rows := h.mailIncidents(initial)
	notices := connectorwire.SyncNotices(rows, at.Add(time.Hour), true)
	if len(notices) != 1 {
		t.Fatalf("first incident: %v", notices)
	}
	for _, i := range rows {
		initial.Stages[i.Health.Stage][i.Health.Subject] = i.Health
	}
	if err := st.PutSetting(t.Context(), mailSyncHealthKey, initial); err != nil {
		t.Fatal(err)
	}
	h.sourceSyncNow = func() time.Time { return at.Add(75 * time.Minute) }
	slowInbox := h.startMailSync(0)
	slowInbox.note(connectorwire.SyncInboxAccount, mailwire.MailAccountID("example"), "")
	observe(connectorwire.SyncArchiveAccount, 90*time.Minute, connectorwire.SyncReadFailed)
	h.sourceSyncNow = func() time.Time { return at.Add(2 * time.Hour) }
	if got := h.saveMailSync(t.Context(), slowInbox); got == nil {
		t.Fatal("the slow Inbox read did not commit")
	}
	if got := connectorwire.SyncNotices(h.mailIncidents(state()), at.Add(2*time.Hour), false); len(got) != 1 || got[0].ID() != notices[0].ID() {
		t.Fatalf("the Archive failure committed before Inbox recovery must keep the queued P1: %v", got)
	}
	h = newBrokenMailHub(t, mail)
	h.store = st
	observe(connectorwire.SyncInboxAccount, 3*time.Hour, connectorwire.SyncReadFailed)
	observe(connectorwire.SyncArchiveAccount, 4*time.Hour, "")
	observe(connectorwire.SyncArchiveAccount, 5*time.Hour, connectorwire.SyncReadFailed)
	observe(connectorwire.SyncInboxAccount, 6*time.Hour, "")
	if got := connectorwire.SyncNotices(h.mailIncidents(state()), at.Add(13*time.Hour), true); len(got) != 0 {
		t.Fatalf("continuous outage reissued after restart: %v", got)
	}
	observe(connectorwire.SyncArchiveAccount, 14*time.Hour, "")
	observe(connectorwire.SyncInboxAccount, 15*time.Hour, connectorwire.SyncReadFailed)
	if got := connectorwire.SyncNotices(h.mailIncidents(state()), at.Add(16*time.Hour), true); len(got) != 1 {
		t.Fatalf("next outage after full recovery: %v", got)
	}
}

type memPushStore struct {
	*memStore
	pushMu sync.Mutex
	pushes []assistantwire.Notification
}

func (s *memPushStore) UpdateSettingWithPushes(_ context.Context, key string, _ time.Time, edit func(json.RawMessage) (json.RawMessage, []assistantwire.Notification, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		s.settings = map[string]json.RawMessage{}
	}
	raw := s.settings[key]
	next, items, err := edit(raw)
	if err != nil {
		return err
	}
	if next != nil {
		s.settings[key] = next
	}
	if len(items) > 0 {
		s.pushMu.Lock()
		s.pushes = append(s.pushes, items...)
		s.pushMu.Unlock()
	}
	return nil
}

func (s *memPushStore) takePushes() []assistantwire.Notification {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	out := append([]assistantwire.Notification(nil), s.pushes...)
	s.pushes = nil
	return out
}

type statusHealthTestConnector struct {
	id     string
	mu     sync.Mutex
	status connector.Status
}

func (c *statusHealthTestConnector) ID() string   { return c.id }
func (c *statusHealthTestConnector) Name() string { return "LarkX" }
func (c *statusHealthTestConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapStatus, connector.CapInbox},
		Proxy:        true,
	}
}
func (c *statusHealthTestConnector) Status(context.Context) connector.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}
func (*statusHealthTestConnector) Collect(context.Context) ([]connector.InboxThing, error) {
	return nil, nil
}
func (*statusHealthTestConnector) Reply(context.Context, connector.InboxReply) error {
	return nil
}
func (c *statusHealthTestConnector) setStatus(st connector.Status) {
	c.mu.Lock()
	c.status = st
	c.mu.Unlock()
}

func TestSourceSyncConnectorHealthOutagesAndDeduplicatedAlerting(t *testing.T) {
	ctx := t.Context()
	st := &memPushStore{memStore: newMemStore()}
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	reg := connector.NewRegistry(nil)
	larkx := &statusHealthTestConnector{id: "larkx"}
	if err := reg.Add(larkx); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFeed("larkx", connector.FeedInbox, true); err != nil {
		t.Fatal(err)
	}
	h := &Manager{
		connectors:    reg,
		store:         st,
		started:       make(chan struct{}),
		sourceSyncNow: func() time.Time { return now },
	}
	close(h.started)

	queue := func() []assistantwire.Notification {
		t.Helper()
		if err := h.QueueSourceSyncNotices(ctx, now, func(n connectorwire.SyncNotice) assistantwire.Notification {
			return assistantwire.Notification{
				ID:         n.ID(),
				Kind:       assistantwire.NotifyPush,
				Level:      string(n.Level),
				RelatedKey: n.RelatedKey(),
				Body:       "source sync alert",
			}
		}); err != nil {
			t.Fatal(err)
		}
		return st.takePushes()
	}

	// 1. Brief transient WS disconnect (< 2m grace window) must NOT alert.
	dcStart := now
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadFailed,
			FailureSince:  dcStart,
			Failures:      1,
			Sustained:     false,
			LastAttemptAt: now,
		}},
	})
	now = dcStart.Add(30 * time.Second)
	if got := queue(); len(got) != 0 {
		t.Fatalf("brief transient WS disconnect should not alert, got %+v", got)
	}

	// 2. Prolonged WS disconnect (>= 2m) emits exactly ONE deduplicated P1 alert.
	now = dcStart.Add(2 * time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadFailed,
			FailureSince:  dcStart,
			Failures:      4,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	got := queue()
	if len(got) != 1 || got[0].Level != string(connectorwire.SyncNoticeImportant) {
		t.Fatalf("prolonged WS disconnect = %+v, want 1 P1 alert", got)
	}
	firstAlertID := got[0].ID

	// Repeated sweeps and transitioning into silent stall / rate-limit during the SAME uninterrupted episode emit 0 extra alerts.
	now = dcStart.Add(5 * time.Minute)
	if dup := queue(); len(dup) != 0 {
		t.Fatalf("same disconnect episode re-alerted: %+v", dup)
	}
	now = dcStart.Add(10 * time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadTimeout,
			FailureSince:  now.Add(-3 * time.Minute),
			Failures:      5,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	if dup := queue(); len(dup) != 0 {
		t.Fatalf("transitioning disconnect -> stall within same episode emitted duplicate alert: %+v", dup)
	}
	// Active outbox reconciliation keeps the original alert ID while outage is ongoing.
	incidents, err := h.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active := connectorwire.SyncNotices(incidents, now, false)
	if len(active) != 1 || active[0].ID() != firstAlertID {
		t.Fatalf("active notices during ongoing outage = %+v, want [%s]", active, firstAlertID)
	}

	// 3. Recovery resets outage state cleanly and cancels active outbox notice.
	now = dcStart.Add(15 * time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncHealthy,
			LastAttemptAt: now,
			LastSuccessAt: now,
		}},
	})
	if got := queue(); len(got) != 0 {
		t.Fatalf("healthy recovery should not emit alert: %+v", got)
	}
	incidents, err = h.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if valid := connectorwire.SyncNotices(incidents, now, false); len(valid) != 0 {
		t.Fatalf("recovered connector still has active notices: %+v", valid)
	}

	// 4. Rapid flap within cooldown is suppressed; after cooldown elapses, a silent stall alerts cleanly.
	now = dcStart.Add(30 * time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadTimeout,
			FailureSince:  now.Add(-4 * time.Minute),
			Failures:      1,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	if flap := queue(); len(flap) != 0 {
		t.Fatalf("outage within cooldown must be suppressed, got %+v", flap)
	}
	// Recover cleanly, advance past 12h cooldown, then hit sustained rate-limit 429 -> emits 1 P1 alert.
	now = dcStart.Add(35 * time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncHealthy,
			LastAttemptAt: now,
			LastSuccessAt: now,
		}},
	})
	queue()

	now = dcStart.Add(13 * time.Hour)
	rlStart := now.Add(-3 * time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadRateLimited,
			FailureSince:  rlStart,
			Failures:      4,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	if rlAlerts := queue(); len(rlAlerts) != 1 || rlAlerts[0].Level != string(connectorwire.SyncNoticeImportant) {
		t.Fatalf("sustained rate-limit after recovery + cooldown = %+v, want 1 P1 alert", rlAlerts)
	}

	// 5. Recover cleanly, advance past cooldown, then auth expiry emits ONE immediate P0 alert (no extra P1 later).
	now = dcStart.Add(13*time.Hour + 5*time.Minute)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncHealthy,
			LastAttemptAt: now,
			LastSuccessAt: now,
		}},
	})
	queue()

	now = dcStart.Add(26 * time.Hour)
	larkx.setStatus(connector.Status{
		State: connector.StateNotSignedIn,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncReconnect,
			Code:          connectorwire.SyncReadLoginRefused,
			FailureSince:  now,
			Failures:      1,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	if authAlerts := queue(); len(authAlerts) != 1 || authAlerts[0].Level != string(connectorwire.SyncNoticeUrgent) {
		t.Fatalf("auth expiry = %+v, want 1 immediate P0 alert", authAlerts)
	}
	// 2 hours later in the same auth-expired episode: must still emit 0 extra alerts (SingleNotice).
	now = dcStart.Add(28 * time.Hour)
	if authDup := queue(); len(authDup) != 0 {
		t.Fatalf("same auth-expired episode must not emit extra P1/P0 alerts: %+v", authDup)
	}
}

// Regression test for Wave 2 W2-R1-09: a transient non-sustained 429 must never be promoted solely on
// elapsed time or consume the 12-hour alert cooldown; also verifies JSON wire decoding from Python ConnectorStatus.
func TestSourceSyncConnectorTransient429DoesNotConsumeCooldown(t *testing.T) {
	ctx := t.Context()
	st := &memPushStore{memStore: newMemStore()}
	start := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	now := start

	reg := connector.NewRegistry(nil)
	larkx := &statusHealthTestConnector{id: "larkx"}
	if err := reg.Add(larkx); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFeed("larkx", connector.FeedInbox, true); err != nil {
		t.Fatal(err)
	}
	h := &Manager{
		connectors:    reg,
		store:         st,
		started:       make(chan struct{}),
		sourceSyncNow: func() time.Time { return now },
	}
	close(h.started)

	setRawJSON := func(raw string) {
		t.Helper()
		var parsed connector.Status
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("unmarshal connector status JSON: %v", err)
		}
		larkx.setStatus(parsed)
	}
	queue := func() []assistantwire.Notification {
		t.Helper()
		if err := h.QueueSourceSyncNotices(ctx, now, func(n connectorwire.SyncNotice) assistantwire.Notification {
			return assistantwire.Notification{ID: n.ID(), Kind: assistantwire.NotifyPush, Level: string(n.Level)}
		}); err != nil {
			t.Fatal(err)
		}
		return st.takePushes()
	}

	// Single non-sustained 429 decoded directly from wire JSON format emitted by Python Connector.status().
	setRawJSON(`{
		"state": "ok",
		"sync_health": [{
			"channel": "im",
			"stage": "inbox_account",
			"state": "partial_failure",
			"code": "rate_limited",
			"failure_since": "2027-01-02T10:00:00Z",
			"failures": 1,
			"last_attempt_at": "2027-01-02T10:00:00Z"
		}]
	}`)
	now = start.Add(3 * time.Minute)
	if got := queue(); len(got) != 0 {
		t.Fatalf("transient non-sustained 429 must not alert or burn cooldown on elapsed time, got %+v", got)
	}

	// Recover, then encounter a real prolonged WS disconnect 10 minutes later: must alert normally (cooldown intact).
	now = start.Add(4 * time.Minute)
	setRawJSON(`{"state": "ok", "sync_health": [{"channel": "im", "stage": "inbox_account", "state": "healthy", "last_attempt_at": "2027-01-02T10:04:00Z", "last_success_at": "2027-01-02T10:04:00Z"}]}`)
	queue()

	now = start.Add(16 * time.Minute)
	setRawJSON(`{
		"state": "ok",
		"sync_health": [{
			"channel": "im",
			"stage": "inbox_account",
			"state": "partial_failure",
			"code": "failed",
			"failure_since": "2027-01-02T10:13:00Z",
			"failures": 4,
			"sustained": true,
			"last_attempt_at": "2027-01-02T10:16:00Z"
		}]
	}`)
	if got := queue(); len(got) != 1 || got[0].Level != string(connectorwire.SyncNoticeImportant) {
		t.Fatalf("subsequent real prolonged disconnect was suppressed or missed: %+v", got)
	}
}

// Regression test for W2-R1-08 Counterexample A (Go alert wiring half): verifies that the 30s production
// polling sequence produced by repeated SID 429s (healthy polls after 5s Retry-After on hit 1, non-sustained
// rate_limited on hit 2, sustained rate_limited on hit 3 at T+135s) fires exactly one deduplicated P1 alert
// without premature firing or duplicate alerts, and resets cleanly after recovery.
func TestSourceSyncConnectorInterleaved30sPollsSustained429EmitsSingleAlert(t *testing.T) {
	ctx := t.Context()
	st := &memPushStore{memStore: newMemStore()}
	t0 := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	now := t0

	reg := connector.NewRegistry(nil)
	larkx := &statusHealthTestConnector{id: "larkx"}
	if err := reg.Add(larkx); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFeed("larkx", connector.FeedInbox, true); err != nil {
		t.Fatal(err)
	}
	h := &Manager{
		connectors:    reg,
		store:         st,
		started:       make(chan struct{}),
		sourceSyncNow: func() time.Time { return now },
	}
	close(h.started)

	poll := func(offset time.Duration, sh connectorwire.SyncHealth) []assistantwire.Notification {
		t.Helper()
		now = t0.Add(offset)
		sh.Channel = "im"
		sh.Stage = connectorwire.SyncInboxAccount
		sh.LastAttemptAt = now
		larkx.setStatus(connector.Status{
			State:      connector.StateOK,
			SyncHealth: []connectorwire.SyncHealth{sh},
		})
		if err := h.QueueSourceSyncNotices(ctx, now, func(n connectorwire.SyncNotice) assistantwire.Notification {
			return assistantwire.Notification{ID: n.ID(), Kind: assistantwire.NotifyPush, Level: string(n.Level)}
		}); err != nil {
			t.Fatal(err)
		}
		return st.takePushes()
	}

	// 15s & 45s: single 429 at t0 whose 5s Retry-After already passed -> healthy, 0 alerts.
	for _, off := range []time.Duration{15 * time.Second, 45 * time.Second} {
		if got := poll(off, connectorwire.SyncHealth{State: connectorwire.SyncHealthy, LastSuccessAt: t0.Add(off)}); len(got) != 0 {
			t.Fatalf("unexpected alert at %v: %+v", off, got)
		}
	}
	// 75s & 105s: hit 2 at 60s -> partial_failure rate_limited, sustained=false -> 0 alerts.
	for _, off := range []time.Duration{75 * time.Second, 105 * time.Second} {
		if got := poll(off, connectorwire.SyncHealth{
			State:        connectorwire.SyncPartial,
			Code:         connectorwire.SyncReadRateLimited,
			FailureSince: t0,
			Failures:     2,
			Sustained:    false,
		}); len(got) != 0 {
			t.Fatalf("premature alert before sustained grace at %v: %+v", off, got)
		}
	}
	// 135s: hit 3 at 120s -> sustained=true, FailureSince=t0 -> exactly 1 P1 alert.
	got135 := poll(135*time.Second, connectorwire.SyncHealth{
		State:        connectorwire.SyncPartial,
		Code:         connectorwire.SyncReadRateLimited,
		FailureSince: t0,
		Failures:     3,
		Sustained:    true,
	})
	if len(got135) != 1 || got135[0].Level != string(connectorwire.SyncNoticeImportant) {
		t.Fatalf("expected 1 P1 alert at 135s for sustained 429, got %+v", got135)
	}
	// 165s & 195s: continued sustained 429 -> 0 duplicate alerts.
	for _, off := range []time.Duration{165 * time.Second, 195 * time.Second} {
		if got := poll(off, connectorwire.SyncHealth{
			State:        connectorwire.SyncPartial,
			Code:         connectorwire.SyncReadRateLimited,
			FailureSince: t0,
			Failures:     4,
			Sustained:    true,
		}); len(got) != 0 {
			t.Fatalf("duplicate alert during same sustained 429 episode at %v: %+v", off, got)
		}
	}
	// 210s: recovery clears active outage.
	if got := poll(210*time.Second, connectorwire.SyncHealth{State: connectorwire.SyncHealthy, LastSuccessAt: t0.Add(210 * time.Second)}); len(got) != 0 {
		t.Fatalf("unexpected alert on recovery: %+v", got)
	}
	// 13h later: a brand-new sustained 429 episode alerts normally.
	t2 := t0.Add(13 * time.Hour)
	gotNext := poll(13*time.Hour+135*time.Second, connectorwire.SyncHealth{
		State:        connectorwire.SyncPartial,
		Code:         connectorwire.SyncReadRateLimited,
		FailureSince: t2,
		Failures:     3,
		Sustained:    true,
	})
	if len(gotNext) != 1 || gotNext[0].Level != string(connectorwire.SyncNoticeImportant) {
		t.Fatalf("future sustained 429 episode after recovery must alert normally, got %+v", gotNext)
	}
}

// Regression test for LXH-R1-02: a stale cached non-sustained disconnect observation (105s < 120s grace)
// must NOT be promoted to sustained by wall-clock sweep time (121s) after the socket already recovered at 110s,
// and must NOT burn the 12-hour alert cooldown.
func TestSourceSyncConnectorStaleCachedDisconnectNotPromotedAfterRecovery(t *testing.T) {
	ctx := t.Context()
	st := &memPushStore{memStore: newMemStore()}
	t0 := time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC)
	now := t0

	reg := connector.NewRegistry(nil)
	larkx := &statusHealthTestConnector{id: "larkx"}
	if err := reg.Add(larkx); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFeed("larkx", connector.FeedInbox, true); err != nil {
		t.Fatal(err)
	}
	h := &Manager{
		connectors:    reg,
		store:         st,
		started:       make(chan struct{}),
		sourceSyncNow: func() time.Time { return now },
	}
	close(h.started)

	queue := func() []assistantwire.Notification {
		t.Helper()
		if err := h.QueueSourceSyncNotices(ctx, now, func(n connectorwire.SyncNotice) assistantwire.Notification {
			return assistantwire.Notification{ID: n.ID(), Kind: assistantwire.NotifyPush, Level: string(n.Level)}
		}); err != nil {
			t.Fatal(err)
		}
		return st.takePushes()
	}

	// 105s poll caches non-sustained disconnect (LastAttemptAt=105s, FailureSince=0s).
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadFailed,
			FailureSince:  t0,
			Failures:      3,
			Sustained:     false,
			LastAttemptAt: t0.Add(105 * time.Second),
		}},
	})
	// Socket recovers at 110s; independent assistant sweep at 121s still reads stale 105s cached status.
	now = t0.Add(121 * time.Second)
	if got := queue(); len(got) != 0 {
		t.Fatalf("stale 105s cached disconnect must not be promoted at 121s sweep, got %+v", got)
	}

	// 135s poll refreshes to healthy.
	now = t0.Add(135 * time.Second)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncHealthy,
			LastAttemptAt: now,
			LastSuccessAt: now,
		}},
	})
	if got := queue(); len(got) != 0 {
		t.Fatalf("unexpected alert on healthy poll: %+v", got)
	}

	// 180s genuine auth expiry must alert immediately (12h cooldown must NOT have been burned).
	now = t0.Add(180 * time.Second)
	larkx.setStatus(connector.Status{
		State: connector.StateNotSignedIn,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncReconnect,
			Code:          connectorwire.SyncReadLoginRefused,
			FailureSince:  now,
			Failures:      1,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	gotAuth := queue()
	if len(gotAuth) != 1 || gotAuth[0].Level != string(connectorwire.SyncNoticeUrgent) {
		t.Fatalf("genuine auth expiry at 180s was suppressed by burned cooldown: %+v", gotAuth)
	}
}

// Regression test for LXH-R1-04: when a connector's status RPC fails (StateError with empty SyncHealth)
// while an undelivered alert is pending in the outbox, SourceSyncIncidents must preserve the active
// notice so outbox reconciliation does NOT discard it; only authoritative healthy recovery clears it.
func TestSourceSyncConnectorMissingStatusPreservesPendingAlertUntilRecovery(t *testing.T) {
	ctx := t.Context()
	st := &memPushStore{memStore: newMemStore()}
	t0 := time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)
	now := t0

	reg := connector.NewRegistry(nil)
	larkx := &statusHealthTestConnector{id: "larkx"}
	if err := reg.Add(larkx); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFeed("larkx", connector.FeedInbox, true); err != nil {
		t.Fatal(err)
	}
	h := &Manager{
		connectors:    reg,
		store:         st,
		started:       make(chan struct{}),
		sourceSyncNow: func() time.Time { return now },
	}
	close(h.started)

	queue := func() []assistantwire.Notification {
		t.Helper()
		if err := h.QueueSourceSyncNotices(ctx, now, func(n connectorwire.SyncNotice) assistantwire.Notification {
			return assistantwire.Notification{ID: n.ID(), Kind: assistantwire.NotifyPush, Level: string(n.Level)}
		}); err != nil {
			t.Fatal(err)
		}
		return st.takePushes()
	}

	// 151s: sustained outage reserves P1 notice (receipt + pending outbox row).
	now = t0.Add(151 * time.Second)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadFailed,
			FailureSince:  t0,
			Failures:      5,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	issued := queue()
	if len(issued) != 1 {
		t.Fatalf("expected 1 P1 alert at 151s, got %+v", issued)
	}
	alertID := issued[0].ID

	// 181s: status RPC fails -> cached status becomes StateError with empty SyncHealth.
	now = t0.Add(181 * time.Second)
	larkx.setStatus(connector.Status{
		State: connector.StateError,
		Error: "larkx 没有回应：rpc timeout",
	})
	incidents, err := h.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	active := connectorwire.SyncNotices(incidents, now, false)
	if len(active) != 1 || active[0].ID() != alertID {
		t.Fatalf("transient status RPC error must preserve pending alert [%s] for outbox reconciliation, got %+v", alertID, active)
	}
	// Queue sweep during missing status must NOT emit duplicate or wipe persisted outage state.
	if dup := queue(); len(dup) != 0 {
		t.Fatalf("unexpected alert during status RPC error: %+v", dup)
	}

	// 211s: status polling recovers reporting the same uninterrupted outage -> notice stays active, 0 duplicates.
	now = t0.Add(211 * time.Second)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncPartial,
			Code:          connectorwire.SyncReadFailed,
			FailureSince:  t0,
			Failures:      6,
			Sustained:     true,
			LastAttemptAt: now,
		}},
	})
	if dup := queue(); len(dup) != 0 {
		t.Fatalf("unexpected duplicate alert when status polling resumed: %+v", dup)
	}

	// 240s: authoritative healthy recovery clears active notices so any undelivered alert can be cancelled.
	now = t0.Add(240 * time.Second)
	larkx.setStatus(connector.Status{
		State: connector.StateOK,
		SyncHealth: []connectorwire.SyncHealth{{
			Channel:       "im",
			Stage:         connectorwire.SyncInboxAccount,
			State:         connectorwire.SyncHealthy,
			LastAttemptAt: now,
			LastSuccessAt: now,
		}},
	})
	incidentsRec, err := h.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if activeRec := connectorwire.SyncNotices(incidentsRec, now, false); len(activeRec) != 0 {
		t.Fatalf("authoritative healthy recovery must clear active notices, got %+v", activeRec)
	}
}
