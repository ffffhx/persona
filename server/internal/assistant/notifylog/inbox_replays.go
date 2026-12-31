package notifylog

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// An inbox replay is the hub's final answer to a push the outbox had kept, for a record that names an inbox item
// (InboxItemID). The inbox wrote on that item that the push was queued, and writes there what became of it once it
// takes the answer from here (InboxReplays). The log only keeps the answers: it never calls the inbox, so the inbox
// is never entered while the log's lock is held, and a write the inbox fails never comes back to the outbox. The
// answers are kept in memory only, never with the log's records: at most maxInboxReplays of them, each for
// inboxReplayMaxAge, and none across a restart. The record itself keeps the settled outcome either way.
const (
	maxInboxReplays   = 64
	inboxReplayMaxAge = pendingOutboxResultMaxAge
)

type inboxReplay struct {
	id, itemID string
	result     assistantwire.NotifyResult
	// at is when the log learned the answer. It is not when a device received anything.
	at time.Time
}

// keepInboxReplayLocked keeps one answer for the inbox. The first answer under an id stays: a replay the outbox
// repeats brings the same one, and the time kept is when it was first learned. Answers older than inboxReplayMaxAge
// and all but the newest maxInboxReplays are dropped, so answers nobody takes do not pile up.
func (c *Component) keepInboxReplayLocked(r inboxReplay) {
	if r.id == "" || r.itemID == "" {
		return
	}
	c.inboxReplays = slices.DeleteFunc(c.inboxReplays, func(old inboxReplay) bool { return r.at.Sub(old.at) > inboxReplayMaxAge })
	if slices.ContainsFunc(c.inboxReplays, func(old inboxReplay) bool { return old.id == r.id }) {
		return
	}
	c.inboxReplays = append(c.inboxReplays, r)
	if over := len(c.inboxReplays) - maxInboxReplays; over > 0 {
		c.inboxReplays = slices.Delete(c.inboxReplays, 0, over)
	}
}

// InboxReplays hands the inbox the answers kept for it, oldest first: each is called once per answer with the
// notification's id, the inbox item its record names, the hub's answer and when the log learned it. An answer is
// handed out only while the book still holds its record, that record names the same inbox item, and a store took it
// (inboxReplayReadyLocked). One whose record is held unsaved (RecordSaved), or in a log with no store, waits here,
// and is handed out with the time it was first learned once a later write saves the record; one whose record left
// the book, saved or not, is never handed out. written are the ids of answers the inbox wrote down before: they are
// dropped first, and an answer it did not name stays for the next call until it is too old. each runs after the
// log's lock is released.
func (c *Component) InboxReplays(written []string, each func(id, itemID string, res assistantwire.NotifyResult, at time.Time)) {
	c.mu.Lock()
	now := time.Now().UTC()
	c.inboxReplays = slices.DeleteFunc(c.inboxReplays, func(r inboxReplay) bool {
		return slices.Contains(written, r.id) || now.Sub(r.at) > inboxReplayMaxAge
	})
	var ready []inboxReplay
	for _, r := range c.inboxReplays {
		if c.inboxReplayReadyLocked(r) {
			ready = append(ready, r)
		}
	}
	c.mu.Unlock()
	if each == nil {
		return
	}
	for _, r := range ready {
		each(r.id, r.itemID, r.result, r.at)
	}
}

// inboxReplayReadyLocked says whether the answer's record is in the book now, under the same id and naming the same
// inbox item, and saved. A record that was never saved and then left the book is no longer among the unsaved ids
// (forgetUnsavedLocked), so that it is not unsaved proves nothing by itself: the record must be there.
func (c *Component) inboxReplayReadyLocked(r inboxReplay) bool {
	if !c.loaded || c.unsaved[r.id] {
		return false
	}
	return slices.ContainsFunc(c.items, func(rec assistantwire.NotificationRecord) bool {
		return string(rec.ID) == r.id && rec.InboxItemID != "" && string(rec.InboxItemID) == r.itemID
	})
}
