package integration_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// The needs-you alert keeps its decisions in the item's marker and the item's listing shows them among its chain's
// entries (inboxcontext/needs_you_alert_log.go). These tests read both sides through the assistant as it is wired:
// the stored chain, which must be the one an inbox without the alert has, and the listing.

// alertDecision is one decision as the item's marker stores it.
type alertDecision struct {
	ID             string    `json:"id"`
	Of             string    `json:"of"`
	At             time.Time `json:"at"`
	Outcome        string    `json:"outcome"`
	Reason         string    `json:"reason"`
	NotificationID string    `json:"notification_id"`
	Text           string    `json:"text"`
}

// alertDecisions are the decisions the stored item's marker keeps, oldest first, read from the marker's stored form.
func alertDecisions(t *testing.T, it assistant.InboxItem) []alertDecision {
	t.Helper()
	if it.NeedsYouAlert == nil {
		return nil
	}
	raw, err := json.Marshal(it.NeedsYouAlert)
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Log []alertDecision `json:"log"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("the marker %s: %v", raw, err)
	}
	return stored.Log
}

// storedSteps is the stored chain as kind/count/id triples. No entry of it is an alert decision unless an earlier
// version wrote one.
func storedSteps(it assistant.InboxItem) []string {
	var out []string
	for _, e := range it.Chain {
		out = append(out, e.Kind+"/"+strconv.Itoa(e.Count)+"/"+e.ID)
	}
	return out
}

// threeBatches brings three batches of one direct chat in, one round each, and returns the stored item once the
// last batch is settled: decided, when the alert is not off.
func threeBatches(t *testing.T, mode string, st *draftServiceMemStore) assistant.InboxItem {
	t.Helper()
	svc, _ := newAlertWiring(t, mode, st)
	var it assistant.InboxItem
	for _, last := range []string{"101", "102", "103"} {
		collectAlertThings(t, svc, alertThing("chat", assistant.KindDM, last, nil))
		settled := func(it assistant.InboxItem) bool { return it.Last == last }
		if mode != "" {
			settled = alertDecided(last)
		}
		it = storedAlertItem(t, st, "chat", settled)
	}
	return it
}

// Record mode stores the chain an inbox with the alert off stores: the same entries with the same counts and ids,
// and the same number of chain ids used. A new item's three batches, and three batches that follow a received entry
// directly (the first decision then comes right after a received entry, where an entry in the chain kept the next
// batch from joining it).
func TestNeedsYouAlertRecordLeavesTheStoredChainAsItIsWithTheAlertOff(t *testing.T) {
	afterReceived := func(st *draftServiceMemStore) {
		seedAlertItem(t, st, "chat", assistant.KindDM, func(it *assistant.InboxItem) {
			it.Chain = []assistant.InboxChainEntry{
				{ID: "c1", Kind: assistant.ChainReceived, Count: 1, At: it.StartedAt},
				{ID: "c2", Kind: assistant.ChainTriaged, At: it.StartedAt},
				{ID: "c3", Kind: assistant.ChainReceived, Count: 2, At: it.StartedAt},
			}
			it.ChainSeq = 3
		})
	}
	for name, seed := range map[string]func(*draftServiceMemStore){"a new item": nil, "after a received entry": afterReceived} {
		t.Run(name, func(t *testing.T) {
			stOff, stRec := newDraftServiceMemStore(), newDraftServiceMemStore()
			if seed != nil {
				seed(stOff)
				seed(stRec)
			}
			off := threeBatches(t, "", stOff)
			rec := threeBatches(t, "record", stRec)
			if got, want := storedSteps(rec), storedSteps(off); !slices.Equal(got, want) || len(want) == 0 {
				t.Fatalf("record mode stored %v, the alert off stored %v", got, want)
			}
			if rec.ChainSeq != off.ChainSeq {
				t.Errorf("record mode used %d chain ids, the alert off %d", rec.ChainSeq, off.ChainSeq)
			}
			if off.NeedsYouAlert != nil || len(alertChainEntries(off)) != 0 {
				t.Errorf("the alert off decided %+v and lists %+v", off.NeedsYouAlert, alertChainEntries(off))
			}
			// Every one of the three decisions is found on its own, and the listing shows each as an entry.
			log := alertDecisions(t, rec)
			if len(log) != 3 {
				t.Fatalf("the marker keeps %+v, want the three batches' decisions", log)
			}
			for i, of := range []string{"101", "102", "103"} {
				if d := log[i]; d.Of != of || d.ID != "a"+strconv.Itoa(i+1) || d.At.IsZero() || d.Outcome == "" || d.Reason == "" || d.Text == "" {
					t.Errorf("decision %d is %+v, want the one for %s with its time, outcome, reason and copy", i, d, of)
				}
			}
			shown := alertChainEntries(rec)
			if len(shown) != 3 {
				t.Fatalf("the listing shows %+v, want the three decisions", shown)
			}
			for i, e := range shown {
				if e.ID != log[i].ID || !e.At.Equal(log[i].At) || e.Text != log[i].Text || e.Via != assistant.ViaAssistant {
					t.Errorf("the listing shows decision %d as %+v, the marker keeps %+v", i, e, log[i])
				}
			}
			ids := map[string]bool{}
			for _, e := range rec.Listed().Chain {
				if ids[e.ID] || e.ID == "" {
					t.Errorf("the listing gives the id %q to two entries: %+v", e.ID, rec.Listed().Chain)
				}
				ids[e.ID] = true
			}
		})
	}
}

// A decision that changes is found beside the one before it, each with its own reason: a group chat that did not
// mention the owner, then does.
func TestNeedsYouAlertAChangedDecisionIsKeptBesideTheOneBefore(t *testing.T) {
	st := newDraftServiceMemStore()
	svc, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, svc, alertThing("group", assistant.KindGroup, "101", nil))
	storedAlertItem(t, st, "group", alertDecided("101"))
	collectAlertThings(t, svc, alertThing("group", assistant.KindMention, "102", nil))
	log := alertDecisions(t, storedAlertItem(t, st, "group", alertDecided("102")))
	if len(log) != 2 || log[0].Of != "101" || log[0].Outcome != inboxcontext.NeedsYouAlertSkipped || log[0].Reason != inboxcontext.NeedsYouAlertGroupNoMention ||
		log[1].Of != "102" || log[1].Outcome != inboxcontext.NeedsYouAlertRecorded || log[1].Reason != inboxcontext.NeedsYouAlertMention {
		t.Fatalf("decisions %+v, want skipped/group_no_mention for 101 and then recorded/mention for 102", log)
	}
}

// Reading never writes what it shows back: after the lists were read and the item was saved again, the stored
// chain holds no decision.
func TestNeedsYouAlertDecisionsShownAreNeverStoredInTheChain(t *testing.T) {
	st := newDraftServiceMemStore()
	svc, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, svc, alertThing("chat", assistant.KindDM, "101", nil))
	storedAlertItem(t, st, "chat", alertDecided("101"))
	for _, path := range []string{"/api/v1/inbox?sources=all", "/api/v1/inbox?sources=all&chain=last", "/api/v1/inbox?sources=all"} {
		alertGet(t, svc, path)
	}
	collectAlertThings(t, svc, alertThing("chat", assistant.KindDM, "102", nil)) // a save after the reads
	after := storedAlertItem(t, st, "chat", alertDecided("102"))
	for _, e := range after.Chain {
		if e.Kind == inboxcontext.NeedsYouAlertChain {
			t.Fatalf("a decision reached the stored chain: %+v", after.Chain)
		}
	}
	if shown := alertChainEntries(after); len(shown) != 2 {
		t.Errorf("the listing shows %+v, want the two decisions", shown)
	}
}

// Entries an earlier version wrote into the stored chain stay as they are, and nothing they used to get in the way
// of is held up by them: the next batch joins the received entry before them, and the stored chain gets no new
// decision. What the chain gets besides (the round sorts the item again, and that is an entry when it says something
// new) is exactly what the same item without the earlier version's entry gets, which is seeded beside it.
func TestNeedsYouAlertEntriesOfAnEarlierVersionStayAndDoNotBlock(t *testing.T) {
	st := newDraftServiceMemStore()
	steps := func(it *assistant.InboxItem) {
		it.Chain = []assistant.InboxChainEntry{
			{ID: "c1", Kind: assistant.ChainReceived, Count: 1, At: it.StartedAt},
			{ID: "c2", Kind: assistant.ChainTriaged, At: it.StartedAt},
			{ID: "c3", Kind: assistant.ChainReceived, Count: 1, At: it.StartedAt},
		}
		it.ChainSeq = 3
	}
	seedAlertItem(t, st, "plain", assistant.KindDM, steps)
	seedAlertItem(t, st, "chat", assistant.KindDM, func(it *assistant.InboxItem) {
		steps(it)
		it.Chain = append(it.Chain, assistant.InboxChainEntry{ID: "c4", Kind: inboxcontext.NeedsYouAlertChain,
			Text: "Recorded: would have alerted", Detail: "A direct message", At: it.StartedAt, Via: assistant.ViaAssistant})
		it.ChainSeq = 4
	})
	before, _ := readAlertItem(st, "chat")
	old, _ := json.Marshal(before.Chain[3])
	svc, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, svc, alertThing("chat", assistant.KindDM, "101", nil), alertThing("plain", assistant.KindDM, "101", nil))
	it := storedAlertItem(t, st, "chat", alertDecided("101"))
	plain := storedAlertItem(t, st, "plain", alertDecided("101"))
	// Both items keep their first three entries, by kind and id, and the one message this round brings joins c3: its
	// count goes from 1 to exactly 2 in each, so a batch counted twice in both shows too.
	for thread, got := range map[string]assistant.InboxItem{"chat": it, "plain": plain} {
		var first []string
		for _, e := range got.Chain[:min(3, len(got.Chain))] {
			first = append(first, e.Kind+"/"+e.ID)
		}
		if !slices.Equal(first, []string{"received/c1", "triaged/c2", "received/c3"}) || got.Chain[0].Count != 1 || got.Chain[2].Count != 2 {
			t.Fatalf("%s: stored %v: want c1, c2 and c3 as they were and the one new message joined to c3, its count 2", thread, storedSteps(got))
		}
	}
	if len(it.Chain) < 4 || it.Chain[3].ID != "c4" || it.Chain[3].Kind != inboxcontext.NeedsYouAlertChain {
		t.Fatalf("stored %v: want the earlier version's entry where it was, after c3", storedSteps(it))
	}
	if kept, _ := json.Marshal(it.Chain[3]); string(kept) != string(old) {
		t.Errorf("the earlier version's entry changed: %s, was %s", kept, old)
	}
	// Apart from that entry, the chain is the one the same item without it has: the same steps with the same counts,
	// and as many chain ids used since.
	kindsAndCounts := func(chain []assistant.InboxChainEntry) (out []string) {
		for _, e := range chain {
			out = append(out, e.Kind+"/"+strconv.Itoa(e.Count))
		}
		return out
	}
	if with, without := kindsAndCounts(slices.Delete(slices.Clone(it.Chain), 3, 4)), kindsAndCounts(plain.Chain); !slices.Equal(with, without) {
		t.Errorf("stored %v beside the earlier version's entry, and %v without it: want the same steps", storedSteps(it), storedSteps(plain))
	}
	if used, plainUsed := it.ChainSeq-4, plain.ChainSeq-3; used != plainUsed {
		t.Errorf("%d chain ids used since, %d by the same item without the earlier version's entry", used, plainUsed)
	}
	for _, e := range it.Chain[4:] {
		if e.Kind == inboxcontext.NeedsYouAlertChain {
			t.Errorf("a decision reached the stored chain: %v", storedSteps(it))
		}
	}
	// The listing shows the earlier version's entry and the new decision, each once.
	shown := alertChainEntries(it)
	if len(shown) != 2 || shown[0].ID != "c4" || shown[1].ID != "a1" {
		t.Errorf("the listing shows %+v, want the earlier version's c4 and the new decision a1", shown)
	}
}

// A done item is summed up in a list asked with chain=last by its last step, not by a decision: neither one the
// marker keeps and the listing shows after that step, nor one an earlier version wrote into the stored chain. The
// count is the number of entries the item's own listing shows. The lists are asked for as the app asks: with since,
// which is what makes the assistant heed chain=last for a list that is not filtered.
func TestNeedsYouAlertDecisionIsNeverTheSummaryOfADoneItem(t *testing.T) {
	st := newDraftServiceMemStore()
	filed := time.Now().UTC().Add(-time.Minute)
	chain := func(it *assistant.InboxItem) {
		it.Chain = []assistant.InboxChainEntry{
			{ID: "c1", Kind: assistant.ChainReceived, Count: 1, At: filed.Add(-time.Minute)},
			{ID: "c2", Kind: assistant.ChainDone, Text: "Filed", At: filed},
		}
		it.ChainSeq, it.DoneAt, it.DoneBy = 2, &filed, "user"
	}
	seedAlertItem(t, st, "kept", assistant.KindDM, func(it *assistant.InboxItem) {
		chain(it)
		later := filed.Add(30 * time.Second).Format(time.RFC3339Nano)
		mark := `{"of":"100","reason":"dm","outcome":"recorded","at":"` + later + `","log_seq":1,"log":[` +
			`{"id":"a1","of":"100","at":"` + later + `","outcome":"recorded","reason":"dm","text":"Recorded","detail":"A direct message"}]}`
		it.NeedsYouAlert = &inboxcontext.NeedsYouAlertMark{}
		if err := json.Unmarshal([]byte(mark), it.NeedsYouAlert); err != nil {
			t.Fatal(err)
		}
	})
	seedAlertItem(t, st, "earlier", assistant.KindDM, func(it *assistant.InboxItem) {
		chain(it)
		it.Chain = append(it.Chain, assistant.InboxChainEntry{ID: "c3", Kind: inboxcontext.NeedsYouAlertChain, Text: "Recorded", At: filed.Add(30 * time.Second)})
		it.ChainSeq = 3
	})
	svc, _ := newAlertWiring(t, "record", st)
	lean := alertListedItems(t, string(alertGet(t, svc, "/api/v1/inbox?since=0&sources=all&chain=last")))
	whole := alertListedItems(t, string(alertGet(t, svc, "/api/v1/inbox?since=0&sources=all")))
	// Each on its own: a decision the marker keeps, and an entry an earlier version stored. One failing does not
	// stand for the other.
	for _, thread := range []string{"kept", "earlier"} {
		t.Run(thread, func(t *testing.T) {
			id := "larkx:" + thread
			if lean[id] == nil || whole[id] == nil {
				t.Fatalf("the done item is listed with chain=last: %v, and without: %v; want both", lean[id] != nil, whole[id] != nil)
			}
			var summary, all []assistant.InboxChainEntry
			if err := json.Unmarshal(lean[id]["chain"], &summary); err != nil || len(summary) != 1 {
				t.Fatalf("the done row lists chain %s (%v), want its one summary entry", lean[id]["chain"], err)
			}
			if summary[0].ID != "c2" || summary[0].Kind != assistant.ChainDone {
				t.Errorf("the done row is summed up by %+v, want its filing", summary[0])
			}
			if err := json.Unmarshal(whole[id]["chain"], &all); err != nil || len(all) != 3 || all[2].Kind != inboxcontext.NeedsYouAlertChain {
				t.Fatalf("the item's own listing shows chain %s (%v), want its two steps and then the decision", whole[id]["chain"], err)
			}
			if all[0].ID != "c1" || all[1].ID != "c2" || all[1].Kind != assistant.ChainDone {
				t.Errorf("the item's own listing shows %s, want c1, its filing c2, then the decision", whole[id]["chain"])
			}
			var count int
			if err := json.Unmarshal(lean[id]["chain_count"], &count); err != nil || count != len(all) {
				t.Errorf("chain_count %s (%v), the item's own listing shows %d entries", lean[id]["chain_count"], err, len(all))
			}
		})
	}
}
