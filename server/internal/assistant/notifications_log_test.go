//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNotificationsLogRecordsNotifyUserAndAcks(t *testing.T) {
	hub := newFakeHub()
	hub.sessions = map[string][]proto.Session{
		"mac": {{MachineID: "mac", SessionID: "chat-1", Title: "Release notes", Assistant: true}},
	}
	s := newTestService(t, hub)
	ctx := context.Background()

	// Record a notify_user tool call.
	res := s.Tool(ctx, ToolCall{
		Name:      "notify_user",
		Arguments: json.RawMessage(`{"title":"Build green","body":"Canary deployment finished"}`),
		MachineID: "mac",
		SessionID: "chat-1",
	})
	if res.IsError {
		t.Fatalf("notify_user failed: %+v", res)
	}

	// Extension tokens must be denied access.
	extReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil)
	extReq.Header.Set(RoleHeader, roleExtension)
	extRec := httptest.NewRecorder()
	s.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusForbidden {
		t.Fatalf("extension GET status = %d, want 403", extRec.Code)
	}

	// Full-access client reads the persisted notification.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Notifications) != 1 {
		t.Fatalf("got %d notifications, want 1: %+v", len(list.Notifications), list.Notifications)
	}
	got := list.Notifications[0]
	if got.Kind != assistantwire.NotificationKindNotifyUser || got.Title != "Build green" || got.Body != "Canary deployment finished" {
		t.Fatalf("unexpected notification: %+v", got)
	}
	if string(got.MachineID) != "mac" || string(got.SessionID) != "chat-1" || got.ConversationTitle != "Release notes" {
		t.Fatalf("unexpected link metadata: %+v", got)
	}
	if got.Ack.State != assistantwire.NotificationAckUnhandled || !got.Ack.At.IsZero() {
		t.Fatalf("new notification should start unhandled, got ack=%+v", got.Ack)
	}

	// Reject invalid ack state with 400 Bad Request.
	badAckRec := httptest.NewRecorder()
	s.ServeHTTP(badAckRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", strings.NewReader(`{"state":"bogus"}`)))
	if badAckRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid ack state status = %d, want 400 body=%s", badAckRec.Code, badAckRec.Body.String())
	}

	// Acknowledge it (omitted body defaults to state=handled), verify persistence across a fresh in-memory cache reload.
	ackRec := httptest.NewRecorder()
	s.ServeHTTP(ackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", nil))
	if ackRec.Code != http.StatusOK {
		t.Fatalf("POST ack status = %d body=%s", ackRec.Code, ackRec.Body.String())
	}
	var ackResp assistantwire.NotificationAckResponse
	if err := json.Unmarshal(ackRec.Body.Bytes(), &ackResp); err != nil {
		t.Fatalf("decode ack: %v", err)
	}
	if ackResp.Notification.Ack.State != assistantwire.NotificationAckHandled || ackResp.Notification.Ack.At.IsZero() {
		t.Fatalf("expected ack state=handled with timestamp after ack, got %+v", ackResp.Notification.Ack)
	}

	// Clear in-memory cache to prove state is loaded from the persistent store.
	s.notifyLog().Unload()

	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET after reload status = %d", rec2.Code)
	}
	var list2 assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &list2); err != nil {
		t.Fatalf("decode reloaded list: %v", err)
	}
	if len(list2.Notifications) != 1 || list2.Notifications[0].Ack.State != assistantwire.NotificationAckHandled || list2.Notifications[0].Ack.At.IsZero() {
		t.Fatalf("persisted ack lost after reload: %+v", list2.Notifications)
	}

	// Reopen (state=unhandled) clears handled state and timestamp.
	unackRec := httptest.NewRecorder()
	s.ServeHTTP(unackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", strings.NewReader(`{"state":"unhandled"}`)))
	if unackRec.Code != http.StatusOK {
		t.Fatalf("POST unack status = %d body=%s", unackRec.Code, unackRec.Body.String())
	}
	var unackResp assistantwire.NotificationAckResponse
	if err := json.Unmarshal(unackRec.Body.Bytes(), &unackResp); err != nil {
		t.Fatalf("decode unack: %v", err)
	}
	if unackResp.Notification.Ack.State != assistantwire.NotificationAckUnhandled || !unackResp.Notification.Ack.At.IsZero() {
		t.Fatalf("expected unhandled ack after state=unhandled, got %+v", unackResp.Notification.Ack)
	}
}

func TestNotificationsLogDeduplicatesLongRoutineRuns(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Seed the node's reply before testing the single completion below.
	ft.d.setSessions("mac", []proto.Session{{
		MachineID: "mac",
		SessionID: "sess-long",
		Title:     "Deep audit",
		Assistant: true,
		Status:    proto.StatusDone,
		LastText:  "Deep audit completed with 0 regressions",
		UpdatedAt: now,
	}})

	longTask := schedule.Task{ID: "job-long", Title: "Deep audit", RunMachineID: "mac", RunSessionID: "sess-long"}
	legacyTask := schedule.Task{ID: "job-legacy", Title: "Legacy check", RunMachineID: "mac", RunSessionID: "sess-legacy"}
	s.fleetTakeSnapshot(Snapshot{Tasks: []assistantwire.TaskView{
		{ID: longTask.ID, Label: longTask.Title, RunMachineID: longTask.RunMachineID, RunSessionID: longTask.RunSessionID},
		{ID: legacyTask.ID, Label: legacyTask.Title, RunMachineID: legacyTask.RunMachineID, RunSessionID: legacyTask.RunSessionID},
	}})

	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{longTask, legacyTask}
	sc.Runs = []schedule.ScheduleRun{
		// 20-minute routine run whose finish arrives via notifyFinishedNow well past the old 10m window.
		{
			ID:        "r-long",
			Kind:      "routine",
			RefID:     "job-long",
			Title:     "Deep audit",
			At:        now.Add(-20 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-long",
		},
		// Legacy routine run (no run_id on its persisted finish record) that finished 18m after start.
		{
			ID:        "r-legacy-1",
			Kind:      "routine",
			RefID:     "job-legacy",
			Title:     "Legacy check",
			At:        now.Add(-25 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-legacy",
		},
		// Subsequent run in the same session 2m after r-legacy-1 finished, with no notification of its own.
		{
			ID:        "r-legacy-2",
			Kind:      "routine",
			RefID:     "job-legacy",
			Title:     "Legacy check",
			At:        now.Add(-5 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-legacy",
		},
	}
	sc.Mu.Unlock()

	// Seed a legacy persisted routine_done record (empty RunID) 18m after r-legacy-1 started.
	if err := s.store().PutSetting(ctx, notifylog.LogSettingKey, struct {
		Items []assistantwire.NotificationRecord `json:"items"`
	}{Items: []assistantwire.NotificationRecord{{
		ID:        "ntf_legacy_long",
		Kind:      assistantwire.NotificationKindRoutinePush,
		Source:    "routine_done",
		Title:     "Legacy check",
		Body:      "Completed after 18 minutes",
		At:        now.Add(-7 * time.Minute),
		MachineID: "mac",
		SessionID: "sess-legacy",
		TaskID:    "job-legacy",
		TaskTitle: "Legacy check",
		Ack:       assistantwire.UnhandledNotificationAck(),
	}}}); err != nil {
		t.Fatalf("seed legacy notification: %v", err)
	}
	s.notifyLog().Unload()

	// Simulate the 20-minute turn for r-long starting right after r-long.At and finishing now.
	tb := s.turnsBook()
	tb.Working("mac/sess-long", now.Add(-20*time.Minute+5*time.Second))
	gen := tb.Ended("mac/sess-long", now.Add(-time.Minute), false)
	s.notifyFinishedNow("mac", "sess-long", gen, s.notifyTimings(), supervisionEnd{})
	// The routine's record is written once the hub has answered its push (off the caller's way).
	waitFor(t, "the routine's notification", func() bool {
		items, _ := s.notifyLog().View()
		for _, it := range items {
			if it.Source == "routine_done" && string(it.SessionID) == "sess-long" {
				return true
			}
		}
		return false
	})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Expect exactly 3 entries:
	// 1. routine_done for r-long (linked by RunID, no duplicate run:r-long)
	// 2. run:r-legacy-2 (uncovered subsequent run, not masked by r-legacy-1's finish record)
	// 3. ntf_legacy_long (legacy record covering r-legacy-1 at +18m, no duplicate run:r-legacy-1)
	if len(list.Notifications) != 3 {
		t.Fatalf("got %d notifications, want 3: %+v", len(list.Notifications), list.Notifications)
	}
	var sawLongDone, sawLegacyDone, sawLegacy2 bool
	for _, it := range list.Notifications {
		switch {
		case it.Source == "routine_done" && string(it.SessionID) == "sess-long":
			sawLongDone = true
			if string(it.RunID) != "r-long" || string(it.TaskID) != "job-long" || it.RunStatus != assistantwire.NotificationRunStatusOK {
				t.Fatalf("routine_done for long run missing run linkage: %+v", it)
			}
		case string(it.ID) == "run:r-long":
			t.Fatalf("long routine run duplicated as fallback run:r-long: %+v", list.Notifications)
		case string(it.ID) == "run:r-legacy-1":
			t.Fatalf("legacy long routine run duplicated as fallback run:r-legacy-1: %+v", list.Notifications)
		case string(it.ID) == "ntf_legacy_long":
			sawLegacyDone = true
		case string(it.ID) == "run:r-legacy-2":
			sawLegacy2 = true
		}
	}
	if !sawLongDone || !sawLegacyDone || !sawLegacy2 {
		t.Fatalf("unexpected notification set (long=%v legacy=%v legacy2=%v): %+v", sawLongDone, sawLegacyDone, sawLegacy2, list.Notifications)
	}
}

// Two queued needs-you alerts get their final answers from the outbox while a third item waits to be decided. The
// pass the outbox starts writes each answer into its item and decides nothing: the waiting item is left alone and no
// push is asked for, also not by the pass the save's own announcement starts. One save writes one row and fails the
// other: only the answer whose row the store took leaves the notifications log, the other stays for a later pass.
// Every id, chat and answer here is made up.
func TestQueuedNeedsYouAlertAnswersAreWrittenWithoutDecidingTheInbox(t *testing.T) {
	t.Setenv(inboxcontext.NeedsYouAlertEnv, "on")
	t.Setenv(inboxcontext.NeedsYouAlertQuietEnv, "")
	synctest.Test(t, func(t *testing.T) { queuedNeedsYouAlertAnswers(t, agentHub(t)) })
}

func queuedNeedsYouAlertAnswers(t *testing.T, h *inboxHub) {
	ctx, s := t.Context(), h.Service
	now := time.Now().UTC()
	first, firstPush := queuedNeedsYouAlert(t, s, "first", now)
	second, secondPush := queuedNeedsYouAlert(t, s, "second", now)
	waiting := needsYouChat("waiting", now) // in "Needs you" and not decided yet: a deciding pass would decide it
	if waiting.Section() != StatusAction || !waiting.Tiered() {
		t.Fatalf("premise: the waiting item is in %q, sorted %v, want it sorted into Needs you", waiting.Section(), waiting.Tiered())
	}
	putItems(s, first, second, waiting)
	h.st.imu.Lock()
	h.st.downID = "second"
	h.st.imu.Unlock()

	held := func() []string {
		var ids []string
		s.notifyLog().InboxReplays(nil, func(id, _ string, _ assistantwire.NotifyResult, _ time.Time) { ids = append(ids, id) })
		return ids
	}
	later := func(it *InboxItem) bool {
		s.inbox.Hold()
		defer s.inbox.Release()
		raw, _ := json.Marshal(it.NeedsYouAlert)
		return strings.Contains(string(raw), `"outcome":"later_sent"`)
	}
	untouched := func() bool { // the waiting item is not decided and no push was asked for
		s.inbox.Hold()
		decided := waiting.NeedsYouAlert != nil
		s.inbox.Release()
		h.f.mu.Lock()
		defer h.f.mu.Unlock()
		return !decided && len(h.f.pushes) == 0
	}

	one := 1
	answer := assistantwire.NotifyResult{OK: true, Devices: &one}
	if err := s.notifyLog().SettleOutbox(ctx, []assistantwire.OutboxNotificationResult{
		{ID: assistantwire.NotificationID(firstPush), Result: answer}, {ID: assistantwire.NotificationID(secondPush), Result: answer}}); err != nil {
		t.Fatalf("settle the outbox's answers: %v", err)
	}
	s.alertInboxNeedsYou(ctx, true) // what the outbox does once it settled a batch
	synctest.Wait()                 // the pass, its save and every pass the save's announcement started have ended
	if !later(first) || !later(second) {
		t.Fatalf("later entry kept: first %v, second %v, want both items to keep theirs", later(first), later(second))
	}
	if got := held(); len(got) != 1 || got[0] != secondPush {
		t.Fatalf("the log holds %v, want only the answer whose row failed kept for a later pass", got)
	}
	if row, writes := h.st.stored("first"); writes != 1 || !strings.Contains(row, `"outcome":"later_sent"`) {
		t.Fatalf("first: written %d times, row %s, want its row stored once with the later entry", writes, row)
	}
	if row, writes := h.st.stored("second"); writes != 0 || row != "" {
		t.Fatalf("second: written %d times, row %s, want nothing stored for the failed row", writes, row)
	}
	if !untouched() {
		t.Fatal("the pass that wrote the answers, or one its save started, decided the waiting item or asked for a push")
	}
}

// needsYouChat is a colleague's direct chat sorted into "Needs you", its newest message not decided yet.
func needsYouChat(id string, now time.Time) *InboxItem {
	colleague := false
	return &InboxItem{ID: id, Source: "larkx", Kind: KindDM, Title: "Example chat", Sender: "Example Sender", Preview: "hello",
		Last: "100", TriagedAt: "100", Tier: TierAction, SenderExternal: &colleague, ArrivedAt: now, UpdatedAt: now}
}

// queuedNeedsYouAlert is such a chat whose alert the outbox kept, with the alert's notification id: the item's marker
// holds the queued entry and the notifications log its saved record.
func queuedNeedsYouAlert(t *testing.T, s *Service, id string, now time.Time) (*InboxItem, string) {
	t.Helper()
	stamp, _ := json.Marshal(now)
	it, push := needsYouChat(id, now), inboxcontext.NeedsYouAlertID(id, "100")
	entry := `{"id":"a1","of":"100","at":` + string(stamp) + `,"outcome":"queued","reason":"dm","notification_id":"` + push + `","push_id":"` + push + `","text":"Alert queued"}`
	raw := `{"of":"100","reason":"dm","outcome":"queued","notification_id":"` + push + `","at":` + string(stamp) + `,"log_seq":1,"log":[` + entry + `]}`
	it.NeedsYouAlert = new(inboxcontext.NeedsYouAlertMark)
	if err := json.Unmarshal([]byte(raw), it.NeedsYouAlert); err != nil {
		t.Fatalf("build the queued marker of %s: %v", id, err)
	}
	rec := assistantwire.NotificationRecord{ID: assistantwire.NotificationID(push), Kind: assistantwire.NotificationKindNotifyUser,
		Source: cardInboxNeedsYou, Title: "Needs you: Example chat", At: now, InboxItemID: assistantwire.ExternalInboxItemID(id)}
	if !s.notifyLog().RecordSaved(t.Context(), rec, false) {
		t.Fatalf("premise: the record of %s was not saved", id)
	}
	return it, push
}

// The outbox's own hand-over writes a queued needs-you alert's answer: nothing here settles the log or starts a pass.
// The alert's push is kept while the hub is away. The hub comes back, an older one that takes each push by itself,
// and answers it with a device: the hand-over empties the outbox, and the item's row is stored once with the later
// entry under the queued alert's notification id. The hub took one push, the alert's, and the item beside it that
// waits to be decided was left alone, so no deciding pass wrote the entry in the outbox's stead. All of it is made up.
func TestTheOutboxWritesAQueuedNeedsYouAlertsAnswer(t *testing.T) {
	t.Setenv(inboxcontext.NeedsYouAlertEnv, "on")
	t.Setenv(inboxcontext.NeedsYouAlertQuietEnv, "")
	h, out, st := newOutboxHub(t), &memOutbox{}, newInboxMemStore()
	h.legacy, h.notifyReply = true, json.RawMessage(`{"ok":true,"devices":1}`)
	b := startOutboxManager(t, h, out)
	waitForCondition(t, 5*time.Second, "the manager to start", func() bool { return b.service() != nil })
	ctx, s, store := t.Context(), b.service(), func() Store { return st }
	s.storeFn.Store(&store) // the inbox's rows and the notifications log are kept where the test reads them
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	it, id := queuedNeedsYouAlert(t, s, "first", now)
	waiting := needsYouChat("waiting", now)
	putItems(s, it, waiting)
	if res, err := b.NotifyRequest(ctx, NotifyRequest{Notification: Notification{ID: id, Kind: NotifyPush, Title: "Needs you: Example chat"}}); err != nil || !res.Queued {
		t.Fatalf("the alert's push with the hub away = %+v, %v, want it queued", res, err)
	}
	h.up.Store(true)
	waitForCondition(t, 10*time.Second, "the hand-over to empty the outbox and the item's row to be stored", func() bool {
		_, writes := st.stored("first")
		return out.len() == 0 && writes > 0
	})
	later := `"outcome":"later_sent","reason":"dm","notification_id":"` + id + `","push_id":"` + id + `"`
	if row, writes := st.stored("first"); writes != 1 || strings.Count(row, later) != 1 {
		t.Fatalf("written %d times, row %s, want one row with one later entry %s", writes, row, later)
	}
	if took := strings.Join(h.taken(), "\n"); strings.Count(took, "push ") != 1 || !strings.Contains(took, "push "+id) {
		t.Fatalf("the hub took %q, want one push, the queued alert's", took)
	}
	s.inbox.Hold()
	defer s.inbox.Release()
	if waiting.NeedsYouAlert != nil {
		t.Fatal("a deciding pass ran beside the outbox's: the waiting item was decided")
	}
}
