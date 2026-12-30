package inboxcontext

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// shownEntry is an entry of a listed chain in these tests: one of the inbox's own, or a decision put in.
type shownEntry struct {
	id, kind, text, detail string
	at                     time.Time
}

func shownStep(e shownEntry) ChainStep { return ChainStepOf(e.kind, e.at) }

func shownDecision(id string, at time.Time, text, detail string) shownEntry {
	return shownEntry{id: id, kind: NeedsYouAlertChain, at: at, text: text, detail: detail}
}

func shownIDs(chain []shownEntry) string {
	ids := make([]string, len(chain))
	for i, e := range chain {
		ids[i] = e.id
	}
	return strings.Join(ids, " ")
}

// A listed chain shows the decisions by time among the chain's own entries, which keep their order: at the same
// time the chain's entry comes first, and decisions that fall in one place keep the order they were made in.
func TestNeedsYouAlertShownPutsDecisionsInByTime(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }
	chain := []shownEntry{
		{id: "c1", kind: "received", at: at(0)},
		{id: "c2", kind: "triaged", at: at(10)},
		{id: "c3", kind: "received", at: at(30)},
	}
	mark := &NeedsYouAlertMark{}
	for _, minutes := range []int{10, 10, 20, 30, 45} { // a1, a2 at c2's time; a3 between; a4 at c3's time; a5 after all
		mark.logDecision(needsYouAlertDecision{Of: strconv.Itoa(minutes), At: at(minutes), Outcome: NeedsYouAlertRecorded, Reason: NeedsYouAlertDM, Text: "text", Detail: "detail"})
	}
	before := shownIDs(chain)
	shown := NeedsYouAlertShown(chain, mark, shownStep, shownDecision)
	if got, want := shownIDs(shown), "c1 c2 a1 a2 a3 c3 a4 a5"; got != want {
		t.Fatalf("shown %q, want %q", got, want)
	}
	if got := shownIDs(chain); got != before || len(chain) != 3 {
		t.Fatalf("the chain handed over was changed: %q, was %q", got, before)
	}
	for _, e := range shown {
		if strings.HasPrefix(e.id, "a") && (e.kind != NeedsYouAlertChain || e.text != "text" || e.detail != "detail" || e.at.IsZero()) {
			t.Errorf("decision %s is shown as %+v, want an alert entry with its time and copy", e.id, e)
		}
	}
	if again := shownIDs(NeedsYouAlertShown(chain, mark, shownStep, shownDecision)); again != shownIDs(shown) {
		t.Errorf("a second listing differs: %q, was %q", again, shownIDs(shown))
	}

	// A decision earlier than every entry comes first; an empty chain shows the decisions alone.
	early := &NeedsYouAlertMark{}
	early.logDecision(needsYouAlertDecision{At: at(-5), Text: "text"})
	if got := shownIDs(NeedsYouAlertShown(chain, early, shownStep, shownDecision)); got != "a1 c1 c2 c3" {
		t.Errorf("a decision before every entry is shown as %q, want it first", got)
	}
	if got := shownIDs(NeedsYouAlertShown(nil, early, shownStep, shownDecision)); got != "a1" {
		t.Errorf("an empty chain shows %q, want the decision alone", got)
	}

	// The chain's own order is kept even where its times are not in order (an entry an earlier version left behind
	// a batch that joined the entry before it).
	unordered := []shownEntry{{id: "c1", kind: "received", at: at(40)}, {id: "c2", kind: NeedsYouAlertChain, at: at(5)}}
	late := &NeedsYouAlertMark{}
	late.logDecision(needsYouAlertDecision{At: at(41), Text: "text"})
	if got := shownIDs(NeedsYouAlertShown(unordered, late, shownStep, shownDecision)); got != "c1 c2 a1" {
		t.Errorf("a chain out of time order is shown as %q, want its entries where they were and the decision last", got)
	}

	// Without a marker, or with one that keeps no decision, the chain is listed as it is.
	for name, m := range map[string]*NeedsYouAlertMark{"no marker": nil, "no decision": {}} {
		if got := NeedsYouAlertShown(chain, m, shownStep, shownDecision); shownIDs(got) != before {
			t.Errorf("%s: shown %q, want the chain as it is", name, shownIDs(got))
		}
	}
}

// The marker keeps the newest NeedsYouAlertLogMax decisions. Their ids go on counting, so an id is never given to
// two decisions of one item, and the marker's stored form carries them and reads them back.
func TestNeedsYouAlertMarkKeepsItsNewestDecisions(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	mark := &NeedsYouAlertMark{state: needsYouAlertMark{Of: "x", Outcome: NeedsYouAlertSkipped, At: t0}}
	const made = NeedsYouAlertLogMax + 5
	for i := 1; i <= made; i++ {
		mark.logDecision(needsYouAlertDecision{Of: strconv.Itoa(i), At: t0.Add(time.Duration(i) * time.Second), Outcome: NeedsYouAlertSkipped, Reason: NeedsYouAlertRecent, Text: "text"})
	}
	log := mark.state.Log
	if len(log) != NeedsYouAlertLogMax || mark.state.LogSeq != made {
		t.Fatalf("keeps %d decisions numbered up to %d, want %d and %d", len(log), mark.state.LogSeq, NeedsYouAlertLogMax, made)
	}
	for i, d := range log {
		n := made - NeedsYouAlertLogMax + i + 1
		if d.ID != "a"+strconv.Itoa(n) || d.Of != strconv.Itoa(n) {
			t.Fatalf("decision %d is %s for %s, want a%d for %d: the newest are kept, oldest first", i, d.ID, d.Of, n, n)
		}
	}

	raw, err := json.Marshal(mark)
	if err != nil {
		t.Fatal(err)
	}
	var back NeedsYouAlertMark
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.state.Log) != NeedsYouAlertLogMax || back.state.LogSeq != made || back.state.Log[0] != log[0] || back.state.Log[NeedsYouAlertLogMax-1] != log[NeedsYouAlertLogMax-1] {
		t.Fatalf("read back %d decisions numbered up to %d, first %+v: %s", len(back.state.Log), back.state.LogSeq, back.state.Log[0], raw)
	}
	// A marker stored before decisions were kept reads back with none, and one without decisions stores no log.
	var old NeedsYouAlertMark
	if err := json.Unmarshal([]byte(`{"of":"100","reason":"dm","outcome":"recorded","at":"2026-01-02T09:00:00Z"}`), &old); err != nil || old.Of() != "100" || len(old.state.Log) != 0 {
		t.Fatalf("an earlier marker read back as %+v (%v)", old, err)
	}
	if raw, _ := json.Marshal(&old); strings.Contains(string(raw), "log") {
		t.Errorf("a marker without decisions stores a log: %s", raw)
	}
}

// What reads a chain's newest entry looks past alert decisions, wherever they are: an earlier version wrote them
// into the stored chain, and a listed chain shows them.
func TestChainTailLooksPastAlertDecisions(t *testing.T) {
	entry := func(kind string) shownEntry { return shownEntry{kind: kind} }
	alert := entry(NeedsYouAlertChain)
	for _, c := range []struct {
		name  string
		chain []shownEntry
		tail  int
	}{
		{"an empty chain", nil, -1},
		{"no decision", []shownEntry{entry("received"), entry("triaged")}, 1},
		{"a decision last", []shownEntry{entry("received"), alert}, 0},
		{"decisions last", []shownEntry{entry("received"), entry("agent_stopped"), alert, alert}, 1},
		{"a decision in between", []shownEntry{entry("received"), alert, entry("done")}, 2},
		{"decisions alone", []shownEntry{alert, alert}, 1},
	} {
		if got := ChainTail(c.chain, shownStep); got != c.tail {
			t.Errorf("%s: tail %d, want %d", c.name, got, c.tail)
		}
	}
	stopped := []shownEntry{entry("received"), entry("agent_stopped"), alert}
	if !ChainTailIs(stopped, shownStep, "agent_stopped") || ChainTailIs(stopped, shownStep, "received") || ChainTailIs(stopped, shownStep, NeedsYouAlertChain) {
		t.Error("an Agent's stop followed by a decision is not read as the chain's last step")
	}
	if ChainTailIs(nil, shownStep, "received") || ChainTailIs([]shownEntry{alert}, shownStep, "received") {
		t.Error("a chain without a step of the inbox's own is read as having one")
	}
}
