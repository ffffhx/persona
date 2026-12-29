package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
)

// GET /api/v1/inbox lists every open item and the newest inboxListDone of the items done within inboxKeepDone. It
// used to list every item done within inboxKeepDone: after a few thousand were marked done at once, a hub listed
// about 10,000 items (21 MB, 0.8 s), every app downloaded and decoded all of them on every inbox push, and Android's
// bounded reader (4 MiB, 100,000 structural tokens) turned the list down altogether. The done items it no longer
// carries are where they were: GET /api/v1/inbox/done pages every done item from the newest (inbox_history.go),
// GET /api/v1/inbox/{id} reads any of them, and the day counts count them all.
//
// The newest are by done_at, not by updated_at: an old item marked done just now is listed, so a client that marked it
// finds it in the next list (its Undo, its Done row). Ties are by id, so the same items give the same list (the
// merged answer's validator, #4739).

// inboxDoneCut is the oldest done item a list still carries (by done_at, then id): a done item older than it is left
// out. The zero value leaves none out (the window holds at most inboxListDone).
type inboxDoneCut = inboxview.DoneCut

// listedDoneCut is where a list of all (connectors' items too) or not cuts the done items within cutoff. Under b.mu.
func (b *inboxBook) listedDoneCut(cutoff time.Time, all bool) inboxDoneCut {
	return inboxview.ListedDoneCut(b.items, inboxWindowRow, cutoff, all, inboxListDone)
}

// inboxWindowRow is what a list's window reads of the item (inboxview.ListRow has the rules).
func inboxWindowRow(it *InboxItem) inboxview.ListRow {
	return inboxview.ListRow{ID: it.ID, DoneAt: it.DoneAt, Merged: it.MergedInto != "", Connector: it.Connector != nil}
}

// inboxShows says whether a list of all (or not) made with cutoff and cut shows the item.
func inboxShows(it *InboxItem, cutoff time.Time, cut inboxDoneCut, all bool) bool {
	return inboxWindowRow(it).Shows(cutoff, cut, all)
}
