package tray

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func trayInput(t *testing.T, todos string) assistantwire.TrayInput {
	t.Helper()
	var in assistantwire.TrayInput
	raw := `{"conversation":"main-chat","main":"main-chat","now":"2026-12-03T09:00:00Z","todos":[` + todos +
		`],"sessions":[],"interactions":[],"plans":{},"feed":[]}`
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	return in
}

const trayTodoHead = `"origin":"main-chat","created_at":"2026-12-03T08:00:00Z","updated_at":"2026-12-03T08:00:00Z","agents":[]`

// The Waiting number is what waits on other people and events. A to-do the assistant looks at again by itself at a set
// time asks nothing of anyone: it is listed, uncounted, and so is an idle step that waits with it. A wait that names
// no party (an older peer's) counts as it always did.
func TestParkedCountLeavesOutTheAssistantsOwnRechecks(t *testing.T) {
	in := trayInput(t, `
		{"id":"t-reply","title":"Confirm the venue",`+trayTodoHead+`,
		 "wait":{"kind":"person_reply","waiting_on":"Alex","party":"someone_else","since":"2026-12-03T08:00:00Z"}},
		{"id":"t-recheck","title":"Look at the release again",`+trayTodoHead+`,
		 "wait":{"kind":"date","party":"assistant","wake_at":"2026-12-04T09:00:00Z","until":"2026-12-04T09:00:00Z","since":"2026-12-03T08:00:00Z"}},
		{"id":"t-recheck-step","title":"Draft the notes","part_of":"t-recheck",`+trayTodoHead+`},
		{"id":"t-unnamed","title":"Renew the certificate",`+trayTodoHead+`,
		 "wait":{"kind":"date","wake_at":"2026-12-05T09:00:00Z","until":"2026-12-05T09:00:00Z","since":"2026-12-03T08:00:00Z"}}`)
	parked := Sort(in, time.UTC).Parked
	if parked == nil || parked.N != 2 {
		t.Fatalf("Waiting counts %+v, want the reply and the unnamed wait: 2", parked)
	}
	uncounted := map[string]bool{}
	for _, row := range parked.Rows {
		uncounted[string(row.Key)] = row.Uncounted
	}
	want := map[string]bool{"task:t-reply": false, "task:t-recheck": true, "task:t-recheck-step": true, "task:t-unnamed": false}
	if len(uncounted) != len(want) {
		t.Fatalf("Waiting lists %v, want all four rows", uncounted)
	}
	for key, skip := range want {
		if got, listed := uncounted[key]; !listed || got != skip {
			t.Errorf("%s: listed %v uncounted %v, want listed and uncounted %v", key, listed, got, skip)
		}
	}
}

// A step that waits on someone under a parent the assistant rechecks still counts: its own wait decides.
func TestParkedCountKeepsAStepThatWaitsOnSomeone(t *testing.T) {
	in := trayInput(t, `
		{"id":"t-recheck","title":"Look at the release again",`+trayTodoHead+`,
		 "wait":{"kind":"date","party":"assistant","wake_at":"2026-12-04T09:00:00Z","since":"2026-12-03T08:00:00Z"}},
		{"id":"t-review","title":"Get the notes reviewed","part_of":"t-recheck",`+trayTodoHead+`,
		 "wait":{"kind":"merge_review","waiting_on":"Sam","party":"someone_else","since":"2026-12-03T08:00:00Z"}}`)
	if parked := Sort(in, time.UTC).Parked; parked == nil || parked.N != 1 {
		t.Fatalf("Waiting counts %+v, want the group once for its step's wait on Sam", parked)
	}
}

// A wait on the owner is filed by the manager's view under Needs you: it is the owner's to end, so it is neither
// listed nor counted in Waiting even though the row still carries its wait.
func TestAWaitOnTheOwnerIsNeedsYouNotParked(t *testing.T) {
	in := trayInput(t, `
		{"id":"t-owner","title":"Pick the venue",`+trayTodoHead+`,
		 "view":{"phase":"needs_you","section":"needs_you","reason":"owner_decides"},
		 "wait":{"kind":"person_reply","reason":"Which venue do you prefer?","party":"owner","since":"2026-12-03T08:00:00Z"}}`)
	b := newBook(nil, in.Interactions, in.Now, in.SideFold)
	e := b.splitAnalysis(&in, time.UTC, Analyze(in.Todos, in.Now))
	if got := keys(e.needsYou); !slices.Equal(got, []string{"task:t-owner"}) {
		t.Errorf("Needs you lists %q, want the wait on the owner", got)
	}
	if got := keys(e.parked); len(got) != 0 {
		t.Errorf("Waiting lists %q, want nothing", got)
	}
	if parked := Sort(in, time.UTC).Parked; parked != nil && (parked.N != 0 || len(parked.Rows) != 0) {
		t.Errorf("Waiting counts %+v, want nothing", parked)
	}
}
