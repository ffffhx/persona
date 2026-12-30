package inboxcontext

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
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

// The rows of a refusal: each message the chain keeps with who wrote it and when, a batch it keeps no message of as
// its count, only the newest ten, and the newest message in words.
func TestNewerMessages(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	own := t0.Add(90 * time.Second).In(time.FixedZone("x", 8*3600))
	row := func(m map[string]any) string {
		at, _ := m["at"].(time.Time)
		if at.Location() != time.UTC {
			t.Errorf("row %v: its time is not in UTC", m)
		}
		return fmt.Sprint(m["sender"], "|", m["text"], "|", m["count"], "|", at.Sub(t0))
	}
	for name, c := range map[string]struct {
		batches []ChainStep
		want    []string
		latest  string
	}{
		"nothing": {nil, nil, ""},
		"two messages of one batch, the second with its own time and sender": {
			[]ChainStep{{sender: "Ann", at: t0, count: 2, messages: []assistantwire.InboxChainMessage{{Text: "Can it be Wednesday?"}, {Sender: "Bo", Text: "Noon at the latest.", At: &own}}}},
			[]string{"Ann|Can it be Wednesday?|<nil>|0s", "Bo|Noon at the latest.|<nil>|1m30s"}, "Bo: Noon at the latest.",
		},
		"a batch the chain keeps no message of is one row with its count, and nothing is quoted": {
			[]ChainStep{{sender: "Ann", at: t0, messages: []assistantwire.InboxChainMessage{{Text: "First."}}}, {sender: "Ann", at: t0.Add(time.Minute), count: 3}},
			[]string{"Ann|First.|<nil>|0s", "Ann|<nil>|3|1m0s"}, "",
		},
		"a countless batch counts as one": {[]ChainStep{{at: t0}}, []string{"|<nil>|1|0s"}, ""},
		"a message without a sender is quoted bare": {
			[]ChainStep{{at: t0, messages: []assistantwire.InboxChainMessage{{Text: "Hello?"}}}}, []string{"|Hello?|<nil>|0s"}, "Hello?",
		},
		"a newest message without words is not quoted": {
			[]ChainStep{{sender: "Ann", at: t0, messages: []assistantwire.InboxChainMessage{{Text: "First."}, {Text: ""}}}}, []string{"Ann|First.|<nil>|0s", "Ann||<nil>|0s"}, "",
		},
	} {
		newer, latest := NewerMessages(c.batches)
		if got := MapSlice(newer, row); !slices.Equal(got, c.want) || latest != c.latest {
			t.Errorf("%s: rows %q latest %q, want %q and %q", name, got, latest, c.want, c.latest)
		}
	}

	var many []assistantwire.InboxChainMessage
	for i := range NewerMessagesMax + 3 {
		many = append(many, assistantwire.InboxChainMessage{Text: fmt.Sprint("m", i)})
	}
	newer, latest := NewerMessages([]ChainStep{{sender: "Ann", at: t0, messages: many}})
	if len(newer) != NewerMessagesMax {
		t.Fatalf("more than the cap: %d rows, want the newest %d", len(newer), NewerMessagesMax)
	}
	if newer[0]["text"] != "m3" || newer[NewerMessagesMax-1]["text"] != "m12" || latest != "Ann: m12" {
		t.Errorf("more than the cap: rows from %v to %v, latest %q; want m3 to m12 and the last one quoted", newer[0]["text"], newer[NewerMessagesMax-1]["text"], latest)
	}
}

// A refused send's body names the messages that came in since the draft and quotes the latest as written; where the
// chain cannot tell, or holds nothing newer, the body is left alone.
func TestNameNewerMessages(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	draft := t0.Add(5 * time.Minute)
	stepOf := func(s ChainStep) ChainStep { return s }
	plain := func() map[string]any { return map[string]any{"code": "reply_target_changed", "error": "plain"} }
	base := []ChainStep{{kind: "received", at: t0, sender: "Ann", messages: []assistantwire.InboxChainMessage{{Text: "Estimate?"}}}, {kind: "handling", at: draft}}

	body := plain()
	NameNewerMessages(i18n.En, body, base, draft, stepOf, "received", "handling")
	if _, named := body["newer_messages"]; named || body["error"] != "plain" {
		t.Errorf("nothing came in since the draft: %v", body)
	}

	body = plain()
	NameNewerMessages(i18n.En, body, append(slices.Clone(base[:1]), ChainStep{kind: "received", at: draft.Add(time.Minute), sender: "Ann",
		messages: []assistantwire.InboxChainMessage{{Text: "Later."}}}), draft, stepOf, "received", "handling")
	if _, named := body["newer_messages"]; named || body["error"] != "plain" {
		t.Errorf("the draft's entry is gone, so the chain cannot tell: %v", body)
	}

	// The latest message is quoted as written, its own punctuation included: a closing full stop stays, and so do a
	// comma, a colon and a question mark inside it.
	const first = "Can it be Wednesday instead?"
	for _, latest := range []string{"Wednesday noon at the latest.", "Wednesday noon, at the latest: OK?"} {
		body = plain()
		NameNewerMessages(i18n.En, body, append(slices.Clone(base), ChainStep{kind: "alert", at: draft}, ChainStep{kind: "received", at: draft.Add(time.Minute),
			sender: "Ann", count: 2, messages: []assistantwire.InboxChainMessage{{Text: first}, {Text: latest}}}), draft, stepOf, "received", "handling")
		newer, _ := body["newer_messages"].([]map[string]any)
		if len(newer) != 2 {
			t.Fatalf("two messages since the draft, the latest %q: %v", latest, body)
		}
		if newer[0]["text"] != first || newer[1]["text"] != latest || newer[1]["sender"] != "Ann" || body["code"] != "reply_target_changed" {
			t.Errorf("two messages since the draft, the latest %q: %v", latest, body)
		}
		if said, _ := body["error"].(string); said == "plain" || !strings.Contains(said, "Ann: "+latest) || strings.Contains(said, first) {
			t.Errorf("the refusal does not quote the latest message %q as written: %q", latest, said)
		}
	}

	body = plain()
	NameNewerMessages(i18n.En, body, append(slices.Clone(base), ChainStep{kind: "received", at: draft.Add(time.Minute), sender: "Ann", count: 2}), draft, stepOf, "received", "handling")
	if newer, _ := body["newer_messages"].([]map[string]any); len(newer) != 1 || newer[0]["count"] != 2 || body["error"] != "plain" {
		t.Errorf("a batch with no kept message is listed and nothing is quoted: %v", body)
	}
}

// ChainStepOf and Batch put each value in its own field: the kind and the time where every entry has them, the
// sender, the count and the messages where a received batch has them. The kind and the sender are different words
// here, so one that landed in the other's field shows.
func TestChainStepOfPutsEachValueInItsField(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	kept := []assistantwire.InboxChainMessage{{Sender: "Bo", Text: "First."}, {Text: "Second."}}
	bare := ChainStepOf("received", at)
	if bare.kind != "received" || !bare.at.Equal(at) || bare.sender != "" || bare.count != 0 || bare.messages != nil {
		t.Errorf("ChainStepOf = %+v, want the kind and the time and nothing else", bare)
	}
	full := bare.Batch("Ann", 3, kept)
	if full.kind != "received" || !full.at.Equal(at) || full.sender != "Ann" || full.count != 3 || !slices.Equal(full.messages, kept) {
		t.Errorf("Batch = %+v, want received at %v from Ann, 3, with the two messages", full, at)
	}
	if bare.sender != "" || bare.count != 0 || bare.messages != nil {
		t.Errorf("Batch changed the step it was called on: %+v", bare)
	}
}
