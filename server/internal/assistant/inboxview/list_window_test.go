package inboxview

import (
	"fmt"
	"testing"
	"time"
)

var windowBase = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// windowAt is the moment minutes after windowBase, as an item's done_at.
func windowAt(minutes int) *time.Time {
	at := windowBase.Add(time.Duration(minutes) * time.Minute)
	return &at
}

func windowRow(r ListRow) ListRow { return r }

// windowItems are the rows by id.
func windowItems(rows ...ListRow) map[string]ListRow {
	items := map[string]ListRow{}
	for _, r := range rows {
		items[r.ID] = r
	}
	return items
}

// A list shows an open item, and a done one from cutoff on that the cut does not leave out. A member of a merged row
// is never shown (its survivor is), and a connector's item only in a list of all.
func TestListRowShows(t *testing.T) {
	cutoff := windowBase
	cut := DoneCut{at: *windowAt(10), id: "m"} // the oldest done item the list carries
	for name, c := range map[string]struct {
		row  ListRow
		cut  DoneCut
		all  bool
		want bool
	}{
		"open":                                   {ListRow{ID: "a"}, DoneCut{}, false, true},
		"open, with a cut":                       {ListRow{ID: "a"}, cut, false, true},
		"open, merged into another":              {ListRow{ID: "a", Merged: true}, DoneCut{}, true, false},
		"done, merged into another":              {ListRow{ID: "a", DoneAt: windowAt(20), Merged: true}, DoneCut{}, true, false},
		"a connector's, not a list of all":       {ListRow{ID: "a", Connector: true}, DoneCut{}, false, false},
		"a connector's, a list of all":           {ListRow{ID: "a", Connector: true}, DoneCut{}, true, true},
		"a connector's done one, not all":        {ListRow{ID: "a", DoneAt: windowAt(20), Connector: true}, DoneCut{}, false, false},
		"a connector's done one, all":            {ListRow{ID: "a", DoneAt: windowAt(20), Connector: true}, DoneCut{}, true, true},
		"done before the cutoff":                 {ListRow{ID: "a", DoneAt: windowAt(-1)}, DoneCut{}, false, false},
		"done a nanosecond before the cutoff":    {ListRow{ID: "a", DoneAt: ptrTime(cutoff.Add(-time.Nanosecond))}, DoneCut{}, false, false},
		"done at the cutoff":                     {ListRow{ID: "a", DoneAt: windowAt(0)}, DoneCut{}, false, true},
		"done after the cutoff, no cut":          {ListRow{ID: "a", DoneAt: windowAt(1)}, DoneCut{}, false, true},
		"newer than the cut":                     {ListRow{ID: "a", DoneAt: windowAt(11)}, cut, false, true},
		"the cut itself":                         {ListRow{ID: "m", DoneAt: windowAt(10)}, cut, false, true},
		"the cut's moment, a later id":           {ListRow{ID: "n", DoneAt: windowAt(10)}, cut, false, true},
		"the cut's moment, an earlier id":        {ListRow{ID: "l", DoneAt: windowAt(10)}, cut, false, false},
		"older than the cut":                     {ListRow{ID: "z", DoneAt: windowAt(9)}, cut, false, false},
		"older than the cut and the cutoff both": {ListRow{ID: "z", DoneAt: windowAt(-5)}, cut, true, false},
	} {
		if got := c.row.Shows(cutoff, c.cut, c.all); got != c.want {
			t.Errorf("%s: Shows = %v, want %v", name, got, c.want)
		}
	}
}

func ptrTime(at time.Time) *time.Time { return &at }

// Up to the limit a list carries every done item within the cutoff and there is no cut; past it the cut is the
// limit-th newest of them, by done_at and, in the same moment, by id from the greatest. Open items, items done before
// the cutoff and, in a list that is not of all, connectors' items are not counted. A merged row's member is counted
// as before: it is the list that leaves it out.
func TestListedDoneCut(t *testing.T) {
	cutoff := windowBase
	noCut := func(t *testing.T, cut DoneCut) {
		t.Helper()
		if !cut.at.IsZero() || cut.id != "" {
			t.Fatalf("cut %+v, want none", cut)
		}
	}
	wantCut := func(t *testing.T, cut DoneCut, at *time.Time, id string) {
		t.Helper()
		if !cut.at.Equal(*at) || cut.id != id {
			t.Fatalf("cut {%v %s}, want {%v %s}", cut.at, cut.id, *at, id)
		}
	}
	done := func(id string, minutes int) ListRow { return ListRow{ID: id, DoneAt: windowAt(minutes)} }

	t.Run("no items", func(t *testing.T) {
		noCut(t, ListedDoneCut(map[string]ListRow{}, windowRow, cutoff, true, 2))
	})
	t.Run("as many as the limit", func(t *testing.T) {
		noCut(t, ListedDoneCut(windowItems(done("a", 1), done("b", 2)), windowRow, cutoff, true, 2))
	})
	t.Run("one past the limit", func(t *testing.T) {
		cut := ListedDoneCut(windowItems(done("a", 1), done("b", 2), done("c", 3)), windowRow, cutoff, true, 2)
		wantCut(t, cut, windowAt(2), "b") // c and b are carried, a is left out
	})
	t.Run("a limit of one", func(t *testing.T) {
		cut := ListedDoneCut(windowItems(done("a", 1), done("b", 2), done("c", 3)), windowRow, cutoff, true, 1)
		wantCut(t, cut, windowAt(3), "c")
	})
	t.Run("what is not counted", func(t *testing.T) {
		items := windowItems(done("a", 1), done("b", 2),
			ListRow{ID: "open"}, ListRow{ID: "open-connector", Connector: true},
			done("before", -1), ListRow{ID: "connector", DoneAt: windowAt(3), Connector: true})
		noCut(t, ListedDoneCut(items, windowRow, cutoff, false, 2))
		// A list of all counts the connector's done item: it is the newest, so b is the oldest carried.
		wantCut(t, ListedDoneCut(items, windowRow, cutoff, true, 2), windowAt(2), "b")
	})
	t.Run("done at the cutoff counts", func(t *testing.T) {
		cut := ListedDoneCut(windowItems(done("edge", 0), done("a", 1), done("b", 2)), windowRow, cutoff, true, 2)
		wantCut(t, cut, windowAt(1), "a")
		noCut(t, ListedDoneCut(windowItems(done("edge", 0), done("a", 1)), windowRow, cutoff, true, 2))
	})
	t.Run("a merged member is counted", func(t *testing.T) {
		items := windowItems(done("a", 1), done("b", 2), ListRow{ID: "member", DoneAt: windowAt(3), Merged: true})
		wantCut(t, ListedDoneCut(items, windowRow, cutoff, true, 2), windowAt(2), "b")
	})
	t.Run("the same moment is ordered by id", func(t *testing.T) {
		items := windowItems(done("a", 5), done("b", 5), done("c", 5), done("d", 5), done("old", 1))
		cut := ListedDoneCut(items, windowRow, cutoff, true, 2)
		wantCut(t, cut, windowAt(5), "c") // d and c are carried
		for id, want := range map[string]bool{"d": true, "c": true, "b": false, "a": false, "old": false} {
			if got := items[id].Shows(cutoff, cut, true); got != want {
				t.Errorf("%s: Shows = %v, want %v", id, got, want)
			}
		}
	})
	t.Run("the list then carries exactly the limit", func(t *testing.T) {
		const limit = 200 // the inbox's
		items := map[string]ListRow{"open": {ID: "open"}}
		for i := range limit + 37 {
			id := fmt.Sprintf("item-%03d", i)
			items[id] = done(id, i/3) // three share each moment
		}
		for _, n := range []int{limit, limit + 1, limit + 37} {
			some := map[string]ListRow{"open": items["open"]}
			for i := range n {
				id := fmt.Sprintf("item-%03d", i)
				some[id] = items[id]
			}
			cut := ListedDoneCut(some, windowRow, cutoff, true, limit)
			shown := 0
			for _, r := range some {
				if r.DoneAt != nil && r.Shows(cutoff, cut, true) {
					shown++
				}
			}
			if shown != limit || !some["open"].Shows(cutoff, cut, true) {
				t.Errorf("%d done items: the list carries %d of them, want %d and the open one", n, shown, limit)
			}
		}
	})
	t.Run("the items are read through row alone, as they are", func(t *testing.T) {
		type stored struct{ row ListRow }
		items := map[string]*stored{}
		for _, r := range []ListRow{done("a", 1), done("b", 2), done("c", 3)} {
			items[r.ID] = &stored{row: r}
		}
		cut := ListedDoneCut(items, func(s *stored) ListRow { return s.row }, cutoff, true, 2)
		wantCut(t, cut, windowAt(2), "b")
		if len(items) != 3 || items["a"].row.ID != "a" || !items["c"].row.DoneAt.Equal(*windowAt(3)) {
			t.Errorf("the items changed: %+v", items)
		}
	})
}

// Up to the limit nothing is allocated: a list of an inbox with few done items costs a count and no more.
func TestListedDoneCutAllocatesNothingUpToTheLimit(t *testing.T) {
	items := windowItems(ListRow{ID: "open"}, ListRow{ID: "a", DoneAt: windowAt(1)}, ListRow{ID: "b", DoneAt: windowAt(2)})
	if n := testing.AllocsPerRun(100, func() { ListedDoneCut(items, windowRow, windowBase, true, 2) }); n != 0 {
		t.Errorf("%v allocations with as many done items as the limit, want none", n)
	}
}
