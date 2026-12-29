package inboxcontext

import (
	"encoding/json"
	"testing"
	"time"
)

// oldNeedsYouAlertMark is the marker as the inbox stored it while its fields were exported: a copy of that struct,
// kept here so that what is stored is checked against something the package's own code does not change with it.
type oldNeedsYouAlertMark struct {
	Of             string    `json:"of"`
	Reason         string    `json:"reason"`
	Outcome        string    `json:"outcome"`
	NotificationID string    `json:"notification_id,omitempty"`
	At             time.Time `json:"at"`
	AlertedAt      time.Time `json:"alerted_at,omitzero"`
	Handled        bool      `json:"handled,omitempty"`
}

// storedMarks are markers as stores hold them, written out by hand, each with the value the old struct read from it.
func storedMarks() map[string]struct {
	stored string
	old    oldNeedsYouAlertMark
} {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return map[string]struct {
		stored string
		old    oldNeedsYouAlertMark
	}{
		"a quiet decision: no notification, no alert time, not handled": {
			`{"of":"100","reason":"group_no_mention","outcome":"skipped","at":"2026-01-02T03:04:05Z"}`,
			oldNeedsYouAlertMark{Of: "100", Reason: "group_no_mention", Outcome: "skipped", At: at},
		},
		"an alert that rang and was handled since": {
			`{"of":"101","reason":"dm","outcome":"sent","notification_id":"inbox-needs-you-item-1-101","at":"2026-01-02T03:04:05.000000006Z","alerted_at":"2026-01-02T03:04:05Z","handled":true}`,
			oldNeedsYouAlertMark{Of: "101", Reason: "dm", Outcome: "sent", NotificationID: "inbox-needs-you-item-1-101",
				At: at.Add(6 * time.Nanosecond), AlertedAt: at, Handled: true},
		},
		"a recorded alert: an alert time and no notification": {
			`{"of":"102","reason":"mention","outcome":"recorded","at":"2026-01-02T03:04:05Z","alerted_at":"2026-01-02T03:05:05Z"}`,
			oldNeedsYouAlertMark{Of: "102", Reason: "mention", Outcome: "recorded", At: at, AlertedAt: at.Add(time.Minute)},
		},
		"an item with no position: the keys that are never left out stay, empty": {
			`{"of":"-","reason":"","outcome":"","at":"0001-01-01T00:00:00Z"}`,
			oldNeedsYouAlertMark{Of: "-"},
		},
	}
}

// sameMark says the marker reads, method by method, as the old struct's fields.
func sameMark(m NeedsYouAlertMark, old oldNeedsYouAlertMark) bool {
	return m.Of() == old.Of && m.Reason() == old.Reason && m.Outcome() == old.Outcome && m.NotificationID() == old.NotificationID &&
		m.At().Equal(old.At) && m.AlertedAt().Equal(old.AlertedAt) && m.state.Handled == old.Handled
}

// The marker is stored as it was while its fields were exported, both ways: what the old struct wrote is read to the
// same values and written back byte for byte (the keys, their order, and the ones left out when empty), and what
// the marker writes the old struct reads to the same value.
func TestNeedsYouAlertMarkKeepsTheStoredFormat(t *testing.T) {
	for name, c := range storedMarks() {
		t.Run(name, func(t *testing.T) {
			if oldWrote, err := json.Marshal(c.old); err != nil || string(oldWrote) != c.stored {
				t.Fatalf("the sample is not what the old struct wrote: %s (%v), sample %s", oldWrote, err, c.stored)
			}
			var m NeedsYouAlertMark
			if err := json.Unmarshal([]byte(c.stored), &m); err != nil {
				t.Fatalf("reading the stored marker: %v", err)
			}
			if !sameMark(m, c.old) {
				t.Fatalf("read %+v, want what the old struct read: %+v", m, c.old)
			}
			wrote, err := json.Marshal(m)
			if err != nil || string(wrote) != c.stored {
				t.Fatalf("wrote %s (%v), want the stored marker byte for byte: %s", wrote, err, c.stored)
			}
			if ptrWrote, err := json.Marshal(&m); err != nil || string(ptrWrote) != c.stored {
				t.Fatalf("through a pointer wrote %s (%v), want %s", ptrWrote, err, c.stored)
			}
			var old oldNeedsYouAlertMark
			if err := json.Unmarshal(wrote, &old); err != nil || !sameMark(m, old) {
				t.Fatalf("the old struct read %+v (%v) from what the marker wrote, want %+v", old, err, c.old)
			}
		})
	}
}

// On an item the marker sits under its own key as before: left out while there is none, the stored object when there
// is one, and a stored null or no key at all reads as none. A key the marker does not know is passed over, as the
// old struct passed it over.
func TestNeedsYouAlertMarkOnAnItemKeepsTheStoredFormat(t *testing.T) {
	type newItem struct {
		ID   string             `json:"id"`
		Mark *NeedsYouAlertMark `json:"needs_you_alert,omitempty"`
	}
	type oldItem struct {
		ID   string                `json:"id"`
		Mark *oldNeedsYouAlertMark `json:"needs_you_alert,omitempty"`
	}
	if wrote, err := json.Marshal(newItem{ID: "a"}); err != nil || string(wrote) != `{"id":"a"}` {
		t.Fatalf("an item with no marker wrote %s (%v), want no key for it", wrote, err)
	}
	for _, stored := range []string{`{"id":"a"}`, `{"id":"a","needs_you_alert":null}`} {
		var it newItem
		if err := json.Unmarshal([]byte(stored), &it); err != nil || it.Mark != nil {
			t.Fatalf("%s read a marker %+v (%v), want none", stored, it.Mark, err)
		}
	}
	for name, c := range storedMarks() {
		stored := `{"id":"a","needs_you_alert":` + c.stored + `}`
		var it newItem
		if err := json.Unmarshal([]byte(stored), &it); err != nil || it.Mark == nil || !sameMark(*it.Mark, c.old) {
			t.Fatalf("%s: read %+v (%v), want %+v", name, it.Mark, err, c.old)
		}
		wrote, err := json.Marshal(it)
		if err != nil || string(wrote) != stored {
			t.Fatalf("%s: wrote %s (%v), want %s", name, wrote, err, stored)
		}
		oldWrote, err := json.Marshal(oldItem{ID: "a", Mark: &c.old})
		if err != nil || string(oldWrote) != string(wrote) {
			t.Fatalf("%s: the old item wrote %s (%v), the new one %s", name, oldWrote, err, wrote)
		}
	}
	var it newItem
	extra := `{"id":"a","needs_you_alert":{"of":"100","reason":"dm","outcome":"sent","at":"2026-01-02T03:04:05Z","later_key":1}}`
	if err := json.Unmarshal([]byte(extra), &it); err != nil || it.Mark == nil || it.Mark.Of() != "100" || it.Mark.Outcome() != "sent" {
		t.Fatalf("a marker with a key from later read %+v (%v), want the keys it knows", it.Mark, err)
	}
}

// Reading a stored marker into one that already holds a decision replaces the keys the stored one has and keeps the
// others, as decoding into the old struct did.
func TestNeedsYouAlertMarkReadsOverAnOlderOne(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	stored := `{"of":"101","reason":"recent","outcome":"skipped","at":"2026-01-02T03:05:05Z"}`
	m := NeedsYouAlertMark{state: needsYouAlertMark{Of: "100", Reason: "dm", Outcome: "sent", NotificationID: "n", At: at, AlertedAt: at, Handled: true}}
	old := oldNeedsYouAlertMark{Of: "100", Reason: "dm", Outcome: "sent", NotificationID: "n", At: at, AlertedAt: at, Handled: true}
	if err := json.Unmarshal([]byte(stored), &m); err != nil {
		t.Fatalf("reading over the marker: %v", err)
	}
	if err := json.Unmarshal([]byte(stored), &old); err != nil {
		t.Fatalf("reading over the old struct: %v", err)
	}
	if !sameMark(m, old) || m.Of() != "101" || m.NotificationID() != "n" || !m.state.Handled {
		t.Fatalf("read over: %+v, want what the old struct holds: %+v", m, old)
	}
}
