package notifylog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func alertRecordForTest(id string) assistantwire.NotificationRecord {
	return assistantwire.NotificationRecord{ID: assistantwire.NotificationID(id), Kind: assistantwire.NotificationKindNotifyUser,
		Source: "inbox_needs_you", Title: "Needs you: Example chat", At: time.Now()}
}

// claimWhyForTest is what ClaimOnceWhy says of id in one word: "claimed", "recorded" (refused, the log holds a saved
// record), "refused" (refused, no saved record) or "unread".
func claimWhyForTest(t *testing.T, l *testLog, id string) string {
	t.Helper()
	switch claimed, recorded, err := l.ClaimOnceWhy(t.Context(), id); {
	case err != nil:
		return "unread"
	case claimed && recorded:
		t.Fatalf("claim of %s was taken and called recorded at once", id)
	case claimed:
		return "claimed"
	case recorded:
		return "recorded"
	}
	return "refused"
}

// storedIDsForTest are the ids of the records the store holds, read from the store and not from the log's memory.
func storedIDsForTest(t *testing.T, l *testLog) []string {
	t.Helper()
	var persisted persistedNotifications
	if _, err := l.h.MemStore().Setting(t.Context(), notificationsKey, &persisted); err != nil {
		t.Fatalf("read the stored log: %v", err)
	}
	ids := make([]string, 0, len(persisted.Items))
	for _, rec := range persisted.Items {
		ids = append(ids, string(rec.ID))
	}
	return ids
}

func heldIDsForTest(l *testLog) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	ids := make([]string, 0, len(l.items))
	for _, rec := range l.items {
		ids = append(ids, string(rec.ID))
	}
	return ids
}

// A record a store took is saved and is found from its id; one whose write failed is not called saved, stays in the
// log here so the same push is not asked for twice, and is called recorded only once a later write saves it.
func TestRecordSavedSaysWhetherAStoreTookTheRecord(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if got := claimWhyForTest(t, l, "ntf_saved"); got != "claimed" {
		t.Fatalf("first claim: %s", got)
	}
	if !l.RecordSaved(ctx, alertRecordForTest("ntf_saved"), false) {
		t.Fatal("a record the store took was not called saved")
	}
	if got, ids := claimWhyForTest(t, l, "ntf_saved"), storedIDsForTest(t, l); got != "recorded" || !slices.Equal(ids, []string{"ntf_saved"}) {
		t.Fatalf("saved record: claim %s, stored %v, want recorded and stored", got, ids)
	}

	l.h.MemStore().FailPuts(errors.New("transient notifications write failure"))
	if got := claimWhyForTest(t, l, "ntf_lost"); got != "claimed" {
		t.Fatalf("claim before the failing write: %s", got)
	}
	if l.RecordSaved(ctx, alertRecordForTest("ntf_lost"), false) {
		t.Fatal("a record whose write failed was called saved")
	}
	if ids := storedIDsForTest(t, l); !slices.Equal(ids, []string{"ntf_saved"}) {
		t.Fatalf("stored %v, want the failed write to have stored nothing", ids)
	}
	if ids := heldIDsForTest(l); !slices.Equal(ids, []string{"ntf_saved", "ntf_lost"}) {
		t.Fatalf("held %v, want the unsaved record kept in memory", ids)
	}
	// The same request again in this process: refused, and not told that a record can be found.
	if got := claimWhyForTest(t, l, "ntf_lost"); got != "refused" {
		t.Fatalf("repeat after a failed write: %s, want refused and not recorded", got)
	}
	if l.ClaimOnce(ctx, "ntf_lost") {
		t.Fatal("ClaimOnce took a claim whose record is held unsaved")
	}
	// The record written again while the store is still down: still one record, still not saved.
	if l.RecordSaved(ctx, alertRecordForTest("ntf_lost"), false) {
		t.Fatal("a second failed write was called saved")
	}
	if ids, got := heldIDsForTest(l), claimWhyForTest(t, l, "ntf_lost"); len(ids) != 2 || got != "refused" {
		t.Fatalf("after a second failed write: held %v, claim %s", ids, got)
	}
	// A record saved before stays recorded while the store is down: the store still holds it.
	if l.RecordSaved(ctx, alertRecordForTest("ntf_saved"), false) {
		t.Fatal("a failed rewrite was called saved")
	}
	if got := claimWhyForTest(t, l, "ntf_saved"); got != "recorded" {
		t.Fatalf("saved record after a failed rewrite: %s, want recorded", got)
	}

	// The store is back: the next write of the book saves the record held unsaved, and it is recorded from then on.
	l.h.MemStore().FailPuts(nil)
	if !l.RecordSaved(ctx, alertRecordForTest("ntf_later"), false) {
		t.Fatal("a write after the store came back was not called saved")
	}
	if ids := storedIDsForTest(t, l); !slices.Equal(ids, []string{"ntf_saved", "ntf_lost", "ntf_later"}) {
		t.Fatalf("stored %v, want the unsaved record written with the next one", ids)
	}
	if got := claimWhyForTest(t, l, "ntf_lost"); got != "recorded" {
		t.Fatalf("after a later write saved it: %s, want recorded", got)
	}
	if len(l.unsaved) != 0 {
		t.Fatalf("unsaved %v, want none once the book is written", l.unsaved)
	}
}

// After a restart only the store speaks: a record whose write failed is not there, so nothing is called recorded;
// one that was saved is recorded for the new process too.
func TestRecordSavedIsReadBackAfterARestart(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	l.h.MemStore().FailPuts(errors.New("transient notifications write failure"))
	l.ClaimOnce(ctx, "ntf_lost")
	if l.RecordSaved(ctx, alertRecordForTest("ntf_lost"), false) {
		t.Fatal("a record whose write failed was called saved")
	}
	restarted := newTestLog(t)
	restarted.h.SetStore(l.h.MemStore())
	if got := claimWhyForTest(t, restarted, "ntf_lost"); got == "recorded" {
		t.Fatal("a record that was never stored is called recorded after a restart")
	}

	l.h.MemStore().FailPuts(nil)
	if !l.RecordSaved(ctx, alertRecordForTest("ntf_lost"), false) {
		t.Fatal("the record written again on a working store was not called saved")
	}
	again := newTestLog(t)
	again.h.SetStore(l.h.MemStore())
	if got := claimWhyForTest(t, again, "ntf_lost"); got != "recorded" {
		t.Fatalf("a stored record after a restart: %s, want recorded", got)
	}
	if rec, ok := listNotificationsForTest(t, again)["ntf_lost"]; !ok || rec.Source != "inbox_needs_you" {
		t.Fatalf("the stored record is not listed after a restart: %+v (found %v)", rec, ok)
	}
}

// A log with no store writes nothing: its records dedupe within the process and are never called saved.
func TestRecordSavedWithoutAStoreIsNotSaved(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	l.h.SetStore(nil)
	if got := claimWhyForTest(t, l, "ntf_memory"); got != "claimed" {
		t.Fatalf("first claim: %s", got)
	}
	if l.RecordSaved(ctx, alertRecordForTest("ntf_memory"), false) {
		t.Fatal("a record of a log with no store was called saved")
	}
	if got := claimWhyForTest(t, l, "ntf_memory"); got != "refused" {
		t.Fatalf("repeat with no store: %s, want refused and not recorded", got)
	}
	// Another write of the book, and one through the candidate path, still store nothing.
	if l.RecordSaved(ctx, alertRecordForTest("ntf_other"), false) {
		t.Fatal("a second record of a log with no store was called saved")
	}
	l.mu.Lock()
	err := l.persistCandidateLocked(ctx, time.Now(), slices.Clone(l.items), maps.Clone(l.ackedRuns), maps.Clone(l.reopenedRuns), l.backgroundSeen.Clone())
	l.mu.Unlock()
	if err != nil {
		t.Fatalf("candidate write with no store: %v", err)
	}
	if got, ids := claimWhyForTest(t, l, "ntf_memory"), heldIDsForTest(l); got != "refused" || len(ids) != 2 || len(l.unsaved) != 2 {
		t.Fatalf("with no store: claim %s, held %v, unsaved %v, want both held and neither saved", got, ids, l.unsaved)
	}
}

// The other write of the whole book (an acknowledgement's candidate) saves a record held unsaved only when the store
// takes it.
func TestCandidateWriteSavesARecordHeldUnsaved(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	candidate := func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.persistCandidateLocked(ctx, time.Now(), slices.Clone(l.items), maps.Clone(l.ackedRuns), maps.Clone(l.reopenedRuns), l.backgroundSeen.Clone())
	}
	l.h.MemStore().FailPuts(errors.New("transient notifications write failure"))
	l.ClaimOnce(ctx, "ntf_lost")
	if l.RecordSaved(ctx, alertRecordForTest("ntf_lost"), false) {
		t.Fatal("a record whose write failed was called saved")
	}
	if err := candidate(); err == nil {
		t.Fatal("candidate write on a failing store returned no error")
	}
	if got := claimWhyForTest(t, l, "ntf_lost"); got != "refused" {
		t.Fatalf("after a failed candidate write: %s, want still not recorded", got)
	}
	l.h.MemStore().FailPuts(nil)
	if err := candidate(); err != nil {
		t.Fatalf("candidate write: %v", err)
	}
	if got, ids := claimWhyForTest(t, l, "ntf_lost"), storedIDsForTest(t, l); got != "recorded" || !slices.Equal(ids, []string{"ntf_lost"}) {
		t.Fatalf("after a candidate write the store took: claim %s, stored %v", got, ids)
	}
	if len(l.unsaved) != 0 {
		t.Fatalf("unsaved %v, want none", l.unsaved)
	}
}

// A store that stays down does not let the unsaved ids grow past the book: an id leaves with its record. The claim
// taken for it stays, so its push is still not asked for twice in this process.
func TestUnsavedIDsLeaveWithTheirRecords(t *testing.T) {
	ctx := context.Background()
	l := newTestLog(t)
	l.h.MemStore().FailPuts(errors.New("notifications store is down"))
	const extra = 5
	for i := range maxNotificationRecords + extra {
		id := fmt.Sprintf("ntf_%03d", i)
		if !l.ClaimOnce(ctx, id) {
			t.Fatalf("claim %s refused", id)
		}
		if l.RecordSaved(ctx, alertRecordForTest(id), false) {
			t.Fatalf("record %s was called saved on a store that is down", id)
		}
	}
	if held := heldIDsForTest(l); len(held) != maxNotificationRecords || len(l.unsaved) != maxNotificationRecords {
		t.Fatalf("held %d records and %d unsaved ids, want %d of each", len(held), len(l.unsaved), maxNotificationRecords)
	}
	if l.unsaved["ntf_000"] || !l.unsaved[fmt.Sprintf("ntf_%03d", maxNotificationRecords+extra-1)] {
		t.Fatal("the unsaved ids are not those of the records still held")
	}
	if got := claimWhyForTest(t, l, "ntf_000"); got != "refused" {
		t.Fatalf("an id whose record left the book: %s, want refused by its claim and not recorded", got)
	}
	if len(l.claims) != maxNotificationRecords+extra {
		t.Fatalf("%d claims, want all %d kept", len(l.claims), maxNotificationRecords+extra)
	}
}
