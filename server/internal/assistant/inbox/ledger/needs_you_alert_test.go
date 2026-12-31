package ledger

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// These tests hand the final answers of queued needs-you alerts to the real book (NeedsYouAlertHost, Save): an answer
// leaves the notifications log only once a store took its item's row. The notifications log is a fake, and every id,
// chat and answer is made up: no hub, connector or database is asked.

// alertLater is a book with two chats whose alerts the outbox kept, "first" and "second", a third, "waiting", that a
// deciding pass would decide, and the notifications log's side of a pass: the final answers it holds for the inbox
// until a pass names them as written.
type alertLater struct {
	t      *testing.T
	b      *Book
	h      *host
	start  time.Time
	items  map[string]*item
	held   map[string]string // notification id -> item id
	marked []bool            // whether each announcement of changed items came from a save of later answers
}

// newAlertLater puts the three chats into b, which has read its store, and stops the clock.
func newAlertLater(t *testing.T, b *Book, h *host) *alertLater {
	t.Helper()
	l := &alertLater{t: t, b: b, h: h, start: time.Now().UTC(), items: map[string]*item{}, held: map[string]string{}}
	for _, id := range []string{"first", "second"} {
		it, push := queuedAlert(t, id, l.start)
		l.items[id], l.held[push] = it, id
	}
	l.items["waiting"] = alertChat("waiting", l.start)
	if w := l.items["waiting"]; w.Section() != record.TierAction || !w.Tiered() {
		t.Fatalf("premise: the waiting item is in %q, sorted %v, want it sorted into Needs you", w.Section(), w.Tiered())
	}
	b.Hold()
	for id, it := range l.items {
		b.Publish(id, it)
	}
	b.Release()
	l.after(0)
	h.told = func(ctx context.Context) { l.marked = append(l.marked, inboxcontext.NeedsYouAnswersOnly(ctx)) }
	return l
}

// alertChat is a colleague's direct chat sorted into "Needs you", its newest message not decided yet.
func alertChat(id string, now time.Time) *item {
	colleague := false
	return &item{ID: id, Source: "larkx", Kind: "dm", Title: "Example chat", Sender: "Example Sender", Preview: "hello",
		Last: "100", TriagedAt: "100", Tier: record.TierAction, SenderExternal: &colleague, ArrivedAt: now, UpdatedAt: now}
}

// queuedAlert is such a chat whose alert the outbox kept, with the alert's notification id: the item's marker holds
// the queued entry.
func queuedAlert(t *testing.T, id string, now time.Time) (*item, string) {
	t.Helper()
	stamp, _ := json.Marshal(now)
	it, push := alertChat(id, now), inboxcontext.NeedsYouAlertID(id, "100")
	entry := `{"id":"a1","of":"100","at":` + string(stamp) + `,"outcome":"queued","reason":"dm","notification_id":"` + push + `","push_id":"` + push + `","text":"Alert queued"}`
	raw := `{"of":"100","reason":"dm","outcome":"queued","notification_id":"` + push + `","at":` + string(stamp) + `,"log_seq":1,"log":[` + entry + `]}`
	it.NeedsYouAlert = new(inboxcontext.NeedsYouAlertMark)
	if err := json.Unmarshal([]byte(raw), it.NeedsYouAlert); err != nil {
		t.Fatalf("build the queued marker of %s: %v", id, err)
	}
	return it, push
}

// after moves the stopped clock to d past the start.
func (l *alertLater) after(d time.Duration) {
	l.h.mu.Lock()
	defer l.h.mu.Unlock()
	l.h.now = l.start.Add(d)
}

// take is the notifications log: it drops the answers named as written and hands out the ones it still holds, each a
// push one device took.
func (l *alertLater) take(written []string, each func(id, itemID string, res assistantwire.NotifyResult, at time.Time)) {
	for _, id := range written {
		delete(l.held, id)
	}
	if each == nil {
		return
	}
	one := 1
	for _, id := range l.holds() {
		each(id, l.held[id], assistantwire.NotifyResult{OK: true, Devices: &one}, l.start)
	}
}

// settle runs one pass that only writes later answers down, over the book as the assistant wires it, with the book's
// own save. Such a pass claims no notification and asks for no push: either fails the test.
func (l *alertLater) settle() {
	l.t.Helper()
	ctx := l.t.Context()
	host := l.b.NeedsYouAlertHost(func(*item, string) bool { return false }).
		Outside(func() string { return "" }, func(items []*item) { l.b.Save(ctx, items) }).
		Replays(ctx, l.take, func(assistantwire.NotifyResult) string { return "" }, l.b.Save).
		Hub(true, func(id string) (bool, bool, error) {
			l.t.Errorf("a pass that only writes answers down claimed %s", id)
			return false, false, nil
		}, func(itemID string, _ assistantwire.Notification) (string, string, string, bool) {
			l.t.Errorf("a pass that only writes answers down asked for a push for %s", itemID)
			return "", "", "", false
		})
	inboxcontext.RunNeedsYouAlerts(inboxcontext.NeedsYouAlertModeAnswers, nil, func() time.Time { return time.Time{} }, host)
}

// holds is the ids of the answers the log still holds, in order.
func (l *alertLater) holds() []string { return slices.Sorted(maps.Keys(l.held)) }

// push is the notification id of the item's alert.
func (l *alertLater) push(id string) string { return inboxcontext.NeedsYouAlertID(id, "100") }

// later counts the later entries the item keeps in memory.
func (l *alertLater) later(id string) int {
	l.b.Hold()
	defer l.b.Release()
	raw, _ := json.Marshal(l.items[id].NeedsYouAlert)
	return strings.Count(string(raw), `"outcome":"later_sent"`)
}

// wantLater fails the test unless each of the two alerted items keeps one later entry in memory.
func (l *alertLater) wantLater(when string) {
	l.t.Helper()
	if first, second := l.later("first"), l.later("second"); first != 1 || second != 1 {
		l.t.Fatalf("%s: later entries kept: first %d, second %d, want one each", when, first, second)
	}
}

// wantHeld fails the test unless the log holds the answers of exactly these items.
func (l *alertLater) wantHeld(when string, items ...string) {
	l.t.Helper()
	want := []string{}
	for _, id := range items {
		want = append(want, l.push(id))
	}
	if got := l.holds(); !slices.Equal(got, want) {
		l.t.Fatalf("%s: the log holds %v, want %v", when, got, want)
	}
}

// undecided fails the test when a pass decided the waiting item, or when an announcement of changed items was not
// marked as a save of later answers: the mark is what keeps the pass the assistant starts for it from deciding.
func (l *alertLater) undecided() {
	l.t.Helper()
	l.b.Hold()
	decided := l.items["waiting"].NeedsYouAlert != nil
	l.b.Release()
	if decided {
		l.t.Fatal("a pass that only writes answers down decided the waiting item")
	}
	if len(l.marked) == 0 || slices.Contains(l.marked, false) {
		l.t.Fatalf("announcements marked as a save of later answers: %v, want every one of at least one", l.marked)
	}
}

// stored is the item's row as the store keeps it, and how many times the store took it.
func (s *rowStore) stored(id string) (row string, writes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.rows[id]), s.writes[id]
}

// wantRow fails the test unless the store took the item's row once, with one later entry under the alert's id.
func (l *alertLater) wantRow(st *rowStore, when, id string) {
	l.t.Helper()
	push := l.push(id)
	later := `"outcome":"later_sent","reason":"dm","notification_id":"` + push + `","push_id":"` + push + `"`
	if row, writes := st.stored(id); writes != 1 || strings.Count(row, later) != 1 {
		l.t.Fatalf("%s: %s written %d times, row %s, want one row with one later entry %s", when, id, writes, row, later)
	}
}

// One save writes one row and fails the other: only the answer whose row the store took leaves the log. The failed
// one is not saved again within a minute, is saved once the minute is over, and leaves the log then. Neither row is
// written twice, and the item that waits to be decided is left alone throughout.
func TestNeedsYouAlertAnswerLeavesTheLogOnlyOnceItsRowIsStored(t *testing.T) {
	b, h, st := loaded(t)
	l := newAlertLater(t, b, h)
	down, tries := true, map[string]int{}
	st.put = func(ctx context.Context, id string, _ []byte) error {
		tries[id]++
		if !inboxcontext.NeedsYouAnswersOnly(ctx) {
			t.Errorf("the row of %s was written by a save not marked as one of later answers", id)
		}
		if down && id == "second" {
			return errDown
		}
		return nil
	}
	wantTries := func(when string, first, second int) {
		t.Helper()
		if tries["first"] != first || tries["second"] != second || tries["waiting"] != 0 {
			t.Fatalf("%s: rows tried %v, want first %d, second %d and the waiting item never", when, tries, first, second)
		}
	}

	l.settle()
	l.wantHeld("one row failed", "second")
	l.wantLater("one row failed")
	l.wantRow(st, "one row failed", "first")
	if row, writes := st.stored("second"); writes != 0 || row != "" {
		t.Fatalf("second: written %d times, row %s, want nothing stored for the failed row", writes, row)
	}
	wantTries("one row failed", 1, 1)

	l.settle() // at once: the failed save does not start the next one
	l.after(59 * time.Second)
	l.settle()
	l.wantHeld("within the minute", "second")
	wantTries("within the minute", 1, 1)

	down = false
	l.after(time.Minute)
	l.settle()
	l.wantHeld("after the minute")
	l.wantLater("after the minute")
	l.wantRow(st, "after the minute", "first")
	l.wantRow(st, "after the minute", "second")
	wantTries("after the minute", 1, 2)

	l.settle() // nothing is held: nothing is saved
	wantTries("with nothing held", 1, 2)
	l.undecided()
}

// A book without a store writes no row, so it confirms no answer: both stay with the log, also a minute later, and
// each item keeps the one later entry the first pass wrote.
func TestNeedsYouAlertAnswersStayWithTheLogWithoutAStore(t *testing.T) {
	b, h := newBook(t, &platformtest.MemStore{})
	if err := b.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b.store() != nil {
		t.Fatal("premise: the book has a store that takes rows")
	}
	l := newAlertLater(t, b, h)

	l.settle()
	l.wantHeld("no store", "first", "second")
	l.wantLater("no store")

	l.after(time.Minute)
	l.settle()
	l.wantHeld("no store, a minute later", "first", "second")
	l.wantLater("no store, a minute later")
	l.undecided()
}

// A save whose every row fails confirms no answer: both stay with the log and nothing is stored. Once the store takes
// rows again and the minute is over, each row is written once and both answers leave the log.
func TestNeedsYouAlertAnswersStayWithTheLogWhenTheWholeSaveFails(t *testing.T) {
	b, h, st := loaded(t)
	l := newAlertLater(t, b, h)
	st.put = func(context.Context, string, []byte) error { return errDown }

	l.settle()
	l.wantHeld("every row failed", "first", "second")
	l.wantLater("every row failed")
	for _, id := range []string{"first", "second", "waiting"} {
		if row, writes := st.stored(id); writes != 0 || row != "" {
			t.Fatalf("%s: written %d times, row %s, want nothing stored while every row fails", id, writes, row)
		}
	}

	st.put = nil
	l.after(time.Minute)
	l.settle()
	l.wantHeld("the store takes rows again")
	l.wantLater("the store takes rows again")
	l.wantRow(st, "the store takes rows again", "first")
	l.wantRow(st, "the store takes rows again", "second")
	if st.has("waiting") {
		t.Fatal("the waiting item's row was written by a pass that only writes answers down")
	}
	l.undecided()
}
