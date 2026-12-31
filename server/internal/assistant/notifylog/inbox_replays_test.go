package notifylog

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Every id, item, title and answer in this file is made up.

// inboxAlertForTest is an alert's record that names an inbox item.
func inboxAlertForTest(id, itemID string) assistantwire.NotificationRecord {
	rec := alertRecordForTest(id)
	rec.InboxItemID = assistantwire.ExternalInboxItemID(itemID)
	return rec
}

func inboxReplaySettled(id string, res assistantwire.NotifyResult) []assistantwire.OutboxNotificationResult {
	return []assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: res}}
}

func inboxReplayDevices(n int) *int { return &n }

// handedToOneRoute is a final answer: the hub handed the push to one device route.
func handedToOneRoute() assistantwire.NotifyResult {
	return assistantwire.NotifyResult{OK: true, Devices: inboxReplayDevices(1)}
}

// inboxReplaysForTest is what InboxReplays hands out after dropping written, as "id@item".
func inboxReplaysForTest(l *testLog, written ...string) (ids []string, at map[string]time.Time, res map[string]assistantwire.NotifyResult) {
	at, res = map[string]time.Time{}, map[string]assistantwire.NotifyResult{}
	l.InboxReplays(written, func(id, itemID string, r assistantwire.NotifyResult, learned time.Time) {
		ids = append(ids, id+"@"+itemID)
		at[id], res[id] = learned, r
	})
	return ids, at, res
}

func keptInboxReplaysForTest(l *testLog) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	ids := make([]string, 0, len(l.inboxReplays))
	for _, r := range l.inboxReplays {
		ids = append(ids, r.id)
	}
	return ids
}

// The final answer to a queued push of a saved record that names an inbox item is handed out with the time the log
// learned it, again on every call until the inbox names it as written, and never after that. A repeat of the answer
// keeps the first one and its time.
func TestInboxReplayIsHandedOutUntilItIsWritten(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if !l.RecordSaved(ctx, inboxAlertForTest("ntf_a", "it_1"), false) {
		t.Fatal("the record was not saved")
	}
	before := time.Now().UTC().Add(-time.Second)
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_a", handedToOneRoute())); err != nil {
		t.Fatalf("settle: %v", err)
	}
	after := time.Now().UTC().Add(time.Second)
	ids, at, res := inboxReplaysForTest(l)
	if !slices.Equal(ids, []string{"ntf_a@it_1"}) {
		t.Fatalf("handed out %v, want the one answer with its item", ids)
	}
	if got := res["ntf_a"]; got.Devices == nil || *got.Devices != 1 || !got.OK {
		t.Fatalf("answer handed out = %+v, want the hub's own", got)
	}
	first := at["ntf_a"]
	if first.Before(before) || first.After(after) {
		t.Fatalf("time handed out %s, want when the log learned the answer (%s..%s)", first, before, after)
	}
	// The outbox repeats the replay with another answer: the first one stays, with its time.
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_a", assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"})); err != nil {
		t.Fatalf("settle again: %v", err)
	}
	ids, at, res = inboxReplaysForTest(l)
	if !slices.Equal(ids, []string{"ntf_a@it_1"}) || !at["ntf_a"].Equal(first) || res["ntf_a"].Held {
		t.Fatalf("after a repeat: %v at %s held=%v, want the first answer and its time %s", ids, at["ntf_a"], res["ntf_a"].Held, first)
	}
	// Named as written: dropped, and not handed out again.
	if ids, _, _ := inboxReplaysForTest(l, "ntf_a"); len(ids) != 0 {
		t.Fatalf("handed out %v in the call that named it written", ids)
	}
	ids, _, _ = inboxReplaysForTest(l)
	if kept := keptInboxReplaysForTest(l); len(ids) != 0 || len(kept) != 0 {
		t.Fatalf("after it was written: handed out %v, kept %v, want nothing", ids, kept)
	}
}

// Only a final answer for a record that names an inbox item is kept: a record of another kind, an answer that is
// unknown, kept for later once more or not acknowledged, keeps nothing for the inbox.
func TestInboxReplayKeepsOnlyFinalAnswersOfInboxRecords(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if !l.RecordSaved(ctx, alertRecordForTest("ntf_plain"), false) || !l.RecordSaved(ctx, inboxAlertForTest("ntf_b", "it_2"), false) {
		t.Fatal("the records were not saved")
	}
	for name, res := range map[string]assistantwire.NotifyResult{
		"unknown at the hub": {OK: true, Unknown: true},
		"kept once more":     {OK: true, Queued: true},
		"not acknowledged":   {},
	} {
		if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_b", res)); err != nil {
			t.Fatalf("%s: settle: %v", name, err)
		}
		if kept := keptInboxReplaysForTest(l); len(kept) != 0 {
			t.Fatalf("%s: kept %v for the inbox, want nothing", name, kept)
		}
	}
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_plain", handedToOneRoute())); err != nil {
		t.Fatalf("settle a record of another kind: %v", err)
	}
	if kept := keptInboxReplaysForTest(l); len(kept) != 0 {
		t.Fatalf("kept %v for a record that names no inbox item", kept)
	}
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_b", assistantwire.NotifyResult{OK: true, Devices: inboxReplayDevices(0), Reason: "no_device"})); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if ids, _, res := inboxReplaysForTest(l); !slices.Equal(ids, []string{"ntf_b@it_2"}) || res["ntf_b"].Reason != "no_device" {
		t.Fatalf("handed out %v (%+v), want the final answer of the inbox record", ids, res["ntf_b"])
	}
}

// An answer learned before its record is written is handed out once the record is saved, with the item the record
// names and the time the answer was first learned.
func TestInboxReplayLearnedBeforeItsRecord(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_early", handedToOneRoute())); err != nil {
		t.Fatalf("settle: %v", err)
	}
	learned := time.Now().UTC().Add(time.Second)
	if ids, _, _ := inboxReplaysForTest(l); len(ids) != 0 {
		t.Fatalf("handed out %v before any record names an item", ids)
	}
	if !l.RecordSaved(ctx, inboxAlertForTest("ntf_early", "it_3"), false) {
		t.Fatal("the record was not saved")
	}
	ids, at, _ := inboxReplaysForTest(l)
	if !slices.Equal(ids, []string{"ntf_early@it_3"}) {
		t.Fatalf("handed out %v, want the answer with the item its record names", ids)
	}
	if at["ntf_early"].After(learned) {
		t.Fatalf("time handed out %s, want when the answer was first learned (before %s)", at["ntf_early"], learned)
	}
}

// An answer whose record no store took is not handed out. It waits, and is handed out with the time it was first
// learned once a later write saves the record: for an answer learned after the record, and for one learned before it.
func TestInboxReplayWaitsForItsRecordToBeSaved(t *testing.T) {
	for _, answerFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("answer first %v", answerFirst), func(t *testing.T) {
			ctx := t.Context()
			l := newTestLog(t)
			settle := func() {
				t.Helper()
				if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_lost", handedToOneRoute())); err != nil {
					t.Fatalf("settle: %v", err)
				}
			}
			if answerFirst {
				settle()
			}
			l.h.MemStore().FailPuts(errors.New("transient notifications write failure"))
			if l.RecordSaved(ctx, inboxAlertForTest("ntf_lost", "it_4"), false) {
				t.Fatal("a record whose write failed was called saved")
			}
			if !answerFirst {
				settle()
			}
			learned := time.Now().UTC().Add(time.Second)
			if ids, _, _ := inboxReplaysForTest(l); len(ids) != 0 {
				t.Fatalf("handed out %v for a record no store took", ids)
			}
			if kept := keptInboxReplaysForTest(l); !slices.Equal(kept, []string{"ntf_lost"}) {
				t.Fatalf("kept %v, want the answer to wait for its record", kept)
			}
			// The write is tried again and the store takes it.
			l.h.MemStore().FailPuts(nil)
			if !l.RecordSaved(ctx, inboxAlertForTest("ntf_lost", "it_4"), false) {
				t.Fatal("the retried write was not called saved")
			}
			ids, at, _ := inboxReplaysForTest(l)
			if !slices.Equal(ids, []string{"ntf_lost@it_4"}) || at["ntf_lost"].After(learned) {
				t.Fatalf("after the record was saved: handed out %v at %s, want the answer with its first time (before %s)", ids, at["ntf_lost"], learned)
			}
		})
	}
}

// A log with no store never calls a record saved, so it never hands an answer to the inbox.
func TestInboxReplayWithoutAStoreIsNeverHandedOut(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	l.h.SetStore(nil)
	if l.RecordSaved(ctx, inboxAlertForTest("ntf_memory", "it_5"), false) {
		t.Fatal("a record of a log with no store was called saved")
	}
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_memory", handedToOneRoute())); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if l.RecordSaved(ctx, inboxAlertForTest("ntf_memory", "it_5"), false) {
		t.Fatal("a second write with no store was called saved")
	}
	if ids, _, _ := inboxReplaysForTest(l); len(ids) != 0 {
		t.Fatalf("handed out %v with no store", ids)
	}
}

// A record that was never saved and then left the book is no longer among the unsaved ids. Its answer is still not
// handed out: the record must be in the book.
func TestInboxReplayOfAnUnsavedRecordThatLeftTheBook(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	l.h.MemStore().FailPuts(errors.New("notifications store is down"))
	if l.RecordSaved(ctx, inboxAlertForTest("ntf_gone", "it_6"), false) {
		t.Fatal("a record whose write failed was called saved")
	}
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_gone", handedToOneRoute())); err != nil {
		t.Fatalf("settle: %v", err)
	}
	for i := range maxNotificationRecords {
		if l.RecordSaved(ctx, alertRecordForTest(fmt.Sprintf("ntf_fill_%03d", i)), false) {
			t.Fatalf("record %d was called saved on a store that is down", i)
		}
	}
	if held := heldIDsForTest(l); slices.Contains(held, "ntf_gone") || l.unsaved["ntf_gone"] {
		t.Fatalf("premise: the record is still held (%v) or still unsaved (%v)", slices.Contains(held, "ntf_gone"), l.unsaved["ntf_gone"])
	}
	// The store is back and takes the book, which no longer holds the record.
	l.h.MemStore().FailPuts(nil)
	if !l.RecordSaved(ctx, alertRecordForTest("ntf_after"), false) {
		t.Fatal("the write after the store came back was not saved")
	}
	if kept := keptInboxReplaysForTest(l); !slices.Equal(kept, []string{"ntf_gone"}) {
		t.Fatalf("premise: kept %v, want the answer still waiting", kept)
	}
	if ids, _, _ := inboxReplaysForTest(l); len(ids) != 0 {
		t.Fatalf("handed out %v for a record that left the book unsaved", ids)
	}
}

// An answer is handed out only for the inbox item its record names: one kept under another item is not.
func TestInboxReplayNamingAnotherItemIsNotHandedOut(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if !l.RecordSaved(ctx, inboxAlertForTest("ntf_a", "it_1"), false) || !l.RecordSaved(ctx, alertRecordForTest("ntf_plain"), false) {
		t.Fatal("the records were not saved")
	}
	now := time.Now().UTC()
	l.mu.Lock()
	l.keepInboxReplayLocked(inboxReplay{id: "ntf_a", itemID: "it_other", result: handedToOneRoute(), at: now})
	l.keepInboxReplayLocked(inboxReplay{id: "ntf_plain", itemID: "it_1", result: handedToOneRoute(), at: now})
	l.keepInboxReplayLocked(inboxReplay{id: "ntf_none", itemID: "", result: handedToOneRoute(), at: now})
	l.keepInboxReplayLocked(inboxReplay{id: "ntf_absent", itemID: "it_1", result: handedToOneRoute(), at: now})
	l.mu.Unlock()
	if kept := keptInboxReplaysForTest(l); !slices.Equal(kept, []string{"ntf_a", "ntf_plain", "ntf_absent"}) {
		t.Fatalf("kept %v, want an answer that names no item not kept at all", kept)
	}
	if ids, _, _ := inboxReplaysForTest(l); len(ids) != 0 {
		t.Fatalf("handed out %v, want none: another item, a record naming no item, and no record", ids)
	}
}

// A settlement whose write fails keeps nothing for the inbox and is tried again whole; the retry keeps the answer
// once, however often it is repeated.
func TestInboxReplayOfASettlementWhoseWriteFailed(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if !l.RecordSaved(ctx, inboxAlertForTest("ntf_a", "it_1"), false) {
		t.Fatal("the record was not saved")
	}
	held := inboxReplaySettled("ntf_a", assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"})
	l.h.MemStore().FailPuts(errors.New("transient notifications write failure"))
	if err := l.SettleOutbox(ctx, held); err == nil {
		t.Fatal("a settlement whose write failed returned no error")
	}
	if kept := keptInboxReplaysForTest(l); len(kept) != 0 {
		t.Fatalf("kept %v after a settlement whose write failed", kept)
	}
	l.h.MemStore().FailPuts(nil)
	for range 3 {
		if err := l.SettleOutbox(ctx, held); err != nil {
			t.Fatalf("settle again: %v", err)
		}
	}
	ids, _, res := inboxReplaysForTest(l)
	if !slices.Equal(ids, []string{"ntf_a@it_1"}) || !res["ntf_a"].Held || res["ntf_a"].Reason != "quiet" {
		t.Fatalf("handed out %v (%+v), want the held answer once", ids, res["ntf_a"])
	}
}

// Answers nobody takes do not pile up: the newest maxInboxReplays stay, and one older than inboxReplayMaxAge is
// dropped when the inbox next asks.
func TestInboxReplaysAreCappedAndExpire(t *testing.T) {
	l := newTestLog(t)
	now := time.Now().UTC()
	const extra = 3
	l.mu.Lock()
	for i := range maxInboxReplays + extra {
		l.keepInboxReplayLocked(inboxReplay{id: fmt.Sprintf("ntf_%03d", i), itemID: "it_1", result: handedToOneRoute(), at: now})
	}
	l.mu.Unlock()
	kept := keptInboxReplaysForTest(l)
	if len(kept) != maxInboxReplays || kept[0] != fmt.Sprintf("ntf_%03d", extra) {
		t.Fatalf("kept %d answers from %s, want the newest %d", len(kept), kept[0], maxInboxReplays)
	}
	l.mu.Lock()
	l.inboxReplays[0].at = now.Add(-inboxReplayMaxAge - time.Minute)
	l.mu.Unlock()
	inboxReplaysForTest(l)
	if kept := keptInboxReplaysForTest(l); len(kept) != maxInboxReplays-1 || slices.Contains(kept, fmt.Sprintf("ntf_%03d", extra)) {
		t.Fatalf("kept %d answers, want the one past its age dropped", len(kept))
	}
}

// The inbox is called after the log's lock is released, so it may take its own lock and call the log back.
func TestInboxReplaysAreHandedOutWithoutTheLogsLock(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if !l.RecordSaved(ctx, inboxAlertForTest("ntf_a", "it_1"), false) {
		t.Fatal("the record was not saved")
	}
	if err := l.SettleOutbox(ctx, inboxReplaySettled("ntf_a", handedToOneRoute())); err != nil {
		t.Fatalf("settle: %v", err)
	}
	called := 0
	l.InboxReplays(nil, func(string, string, assistantwire.NotifyResult, time.Time) {
		called++
		if !l.mu.TryLock() {
			t.Fatal("the log's lock is held while the inbox is called")
		}
		l.mu.Unlock()
	})
	if called != 1 {
		t.Fatalf("called %d times, want once", called)
	}
}
