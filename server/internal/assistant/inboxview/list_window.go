package inboxview

import (
	"slices"
	"time"
)

// ListRow is what a list's window reads of one item: its id, when it was done (nil while open), whether it is a
// member of a merged row, and whether a connector brought it.
type ListRow struct {
	ID        string
	DoneAt    *time.Time
	Merged    bool
	Connector bool
}

// DoneCut is the oldest done item a list still carries (by done_at, then id): a done item older than it is left
// out. The zero value leaves none out (the window holds at most the list's limit).
type DoneCut struct {
	at time.Time
	id string
}

// ListedDoneCut is where a list of all (connectors' items too) or not cuts the done items within cutoff, when it
// carries the newest limit of them. limit must be positive (the inbox's is 200): with none there is no oldest item
// carried to cut at. row reads an item; items is read as it is, under the caller's lock. Up to limit done items
// nothing is allocated; past it only the done items within cutoff are gathered and ordered.
func ListedDoneCut[T any](items map[string]T, row func(T) ListRow, cutoff time.Time, all bool, limit int) DoneCut {
	n := 0
	for _, it := range items {
		if row(it).doneWithin(cutoff, all) {
			n++
		}
	}
	if n <= limit {
		return DoneCut{}
	}
	done := make([]T, 0, n)
	for _, it := range items {
		if row(it).doneWithin(cutoff, all) {
			done = append(done, it)
		}
	}
	slices.SortFunc(done, func(x, y T) int {
		rx, ry := row(x), row(y)
		return DoneOrder(rx.DoneAt, rx.ID, ry.DoneAt, ry.ID)
	})
	last := row(done[limit-1])
	return DoneCut{at: *last.DoneAt, id: last.ID}
}

// doneWithin: a done item within cutoff that a list of all (or not) would show.
func (r ListRow) doneWithin(cutoff time.Time, all bool) bool {
	return r.DoneAt != nil && !r.DoneAt.Before(cutoff) && (all || !r.Connector)
}

// Shows says whether a list of all (or not) made with cutoff and cut shows the item.
func (r ListRow) Shows(cutoff time.Time, cut DoneCut, all bool) bool {
	if r.Merged { // a member of a merged row: its survivor shows
		return false
	}
	if !all && r.Connector {
		return false
	}
	if r.DoneAt == nil {
		return true
	}
	if r.DoneAt.Before(cutoff) {
		return false
	}
	return cut.at.IsZero() || DoneOrder(r.DoneAt, r.ID, &cut.at, cut.id) <= 0
}
