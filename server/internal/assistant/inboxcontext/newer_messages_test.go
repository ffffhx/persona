package inboxcontext

import (
	"slices"
	"testing"
	"time"
)

// The messages that came in after a draft are the received entries after the draft's own handling entry; when the
// chain does not hold that entry, nothing is named.
func TestReceivedAfterDraft(t *testing.T) {
	type entry struct {
		kind string
		at   time.Time
		id   string
	}
	kindOf := func(e entry) string { return e.kind }
	atOf := func(e entry) time.Time { return e.at }
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	draft := t0.Add(5 * time.Minute)
	ids := func(es []entry) []string {
		var out []string
		for _, e := range es {
			out = append(out, e.id)
		}
		return out
	}
	base := []entry{
		{"received", t0, "r1"},
		{"triaged", t0.Add(time.Minute), "t1"},
		{"handling", t0.Add(2 * time.Minute), "taken"}, // the processing conversation took it: not the draft's entry
		{"handling", draft, "draft"},
	}
	for name, c := range map[string]struct {
		chain   []entry
		draftAt time.Time
		want    []string
	}{
		"nothing came in since":                          {base, draft, nil},
		"one batch since":                                {append(slices.Clone(base), entry{"alert", draft, "a1"}, entry{"received", draft.Add(time.Minute), "r2"}), draft, []string{"r2"}},
		"two batches since":                              {append(slices.Clone(base), entry{"received", draft.Add(time.Minute), "r2"}, entry{"alert", draft.Add(time.Minute), "a2"}, entry{"received", draft.Add(2 * time.Minute), "r3"}), draft, []string{"r2", "r3"}},
		"a batch with an older source time still counts": {append(slices.Clone(base), entry{"received", t0, "late"}), draft, []string{"late"}},
		"the draft's time in another zone":               {append(slices.Clone(base), entry{"received", draft.Add(time.Minute), "r2"}), draft.In(time.FixedZone("x", 8*3600)), []string{"r2"}},
		"no draft time":                                  {append(slices.Clone(base), entry{"received", draft.Add(time.Minute), "r2"}), time.Time{}, nil},
		"the draft's entry is gone":                      {[]entry{{"received", t0, "r1"}, {"received", draft.Add(time.Minute), "r2"}}, draft, nil},
		"a later draft answers the earlier batch": {append(slices.Clone(base), entry{"received", draft.Add(time.Minute), "r2"},
			entry{"handling", draft.Add(2 * time.Minute), "redraft"}, entry{"received", draft.Add(3 * time.Minute), "r3"}), draft.Add(2 * time.Minute), []string{"r3"}},
		"an empty chain": {nil, draft, nil},
	} {
		got := ids(ReceivedAfterDraft(c.chain, c.draftAt, kindOf, atOf, "received", "handling"))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
