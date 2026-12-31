package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// NeedsYouAlertHost is the book as a needs-you alert pass reads it (inboxcontext.RunNeedsYouAlerts): the items under
// their own lock, the clock, the user's language and the sources' names, the mutes, the rows the list hides as
// another's duplicate, and the kept listing an item loses when a decision joins its chain's entries. own says whether
// the owner wrote an item. The caller adds what is not the book's: the owner, the saves, the hub and the push.
func (b *Book) NeedsYouAlertHost(own func(it *record.InboxItem, owner string) bool) inboxcontext.NeedsYouAlertHost[*record.InboxItem] {
	return inboxcontext.NeedsYouAlertInbox(&b.mu, func() map[string]*record.InboxItem { return b.items }, (*record.InboxItem).NeedsYouAlertView).
		Reads(b.core.Now, b.UserLang, b.SourceName).
		Judges(own, func(it *record.InboxItem) bool { return b.MutedByLocked(it) != nil }, (*record.InboxItem).OwnerActedSince).
		Hides(func(now time.Time) map[string]bool {
			cutoff := now.Add(-KeepDone)
			duplicates, hidden := record.BuildDuplicateIndex(b.items, true, cutoff, b.ListedDoneCut(cutoff, true)), map[string]bool{}
			for id := range b.items {
				if duplicates.Hidden(id) {
					hidden[id] = true
				}
			}
			return hidden
		}).
		Notes(func(it *record.InboxItem) { b.Relist(it.ID) }) // the item is listed with the decision among its chain's entries
}
