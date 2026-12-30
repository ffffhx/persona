package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// The needs-you alert's period through the assistant as it is wired (inboxcontext/needs_you_alert_period.go): an
// assistant started over the store of the one before it goes on with that one's period when the mode is the same,
// and begins a new one when the mode changed. The rule itself, the alert turned off in between and the times out
// of order are tested in inboxcontext (needs_you_alert_period_test.go).

// keptAlertPeriod is the alert's period as the store keeps it.
func keptAlertPeriod(t *testing.T, st *draftServiceMemStore) (mode string, since, seen time.Time) {
	t.Helper()
	var kept struct {
		Mode  string    `json:"mode"`
		Since time.Time `json:"since"`
		Seen  time.Time `json:"seen"`
	}
	found, err := st.Setting(context.Background(), inboxcontext.NeedsYouAlertPeriodKey, &kept)
	if err != nil || !found {
		t.Fatalf("the store keeps no period (found %v): %v", found, err)
	}
	return kept.Mode, kept.Since, kept.Seen
}

// seedWaitingAlertItem stores a direct chat that arrived at arrived and is in "Needs you" without a decision, as an
// assistant leaves one that it stopped before its pass: the next assistant finds it when it loads the inbox.
func seedWaitingAlertItem(t *testing.T, st *draftServiceMemStore, thread string, arrived time.Time, change func(*assistant.InboxItem)) {
	t.Helper()
	seedAlertItem(t, st, thread, assistant.KindDM, func(it *assistant.InboxItem) {
		it.StartedAt, it.UpdatedAt, it.ArrivedAt = arrived, arrived, arrived
		if change != nil {
			change(it)
		}
	})
}

func TestNeedsYouAlertGoesOnAfterARestartInTheSameMode(t *testing.T) {
	st := newDraftServiceMemStore()
	first, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, first, alertThing("first", assistant.KindDM, "100", nil))
	if mark := storedAlertItem(t, st, "first", alertDecided("100")).NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertRecorded {
		t.Fatalf("first: decided %s/%s, want recorded", mark.Outcome(), mark.Reason())
	}
	mode, began, _ := keptAlertPeriod(t, st)
	if mode != inboxcontext.NeedsYouAlertModeRecord || began.IsZero() {
		t.Fatalf("the first assistant kept the period %q since %s, want record since its start", mode, began)
	}

	// A message arrives while the first assistant runs and is not decided before it stops.
	arrived := time.Now().UTC()
	seedWaitingAlertItem(t, st, "waited", arrived, nil)
	alertClockPast(t, arrived)

	// The same mode: the period goes on, and the message from before the restart is decided like any other.
	next, _ := newAlertWiring(t, "record", st)
	collectAlertThings(t, next, alertThing("new", assistant.KindDM, "100", nil))
	if mark := storedAlertItem(t, st, "waited", alertDecided("100")).NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertRecorded || mark.Reason() != inboxcontext.NeedsYouAlertDM {
		t.Fatalf("waited: decided %s/%s after a restart in the same mode, want recorded/dm", mark.Outcome(), mark.Reason())
	}
	if mode, since, seen := keptAlertPeriod(t, st); mode != inboxcontext.NeedsYouAlertModeRecord || !since.Equal(began) || seen.Before(arrived) {
		t.Fatalf("after the restart the store keeps %q since %s seen %s, want the first assistant's period, seen by the second", mode, since, seen)
	}

	// The mode changes: a new period. What arrived before it stays quiet, and a reply suggestion drafted after it
	// began does not make that message a new one.
	late := time.Now().UTC()
	seedWaitingAlertItem(t, st, "late", late, nil)
	seedWaitingAlertItem(t, st, "drafted-since", late, func(it *assistant.InboxItem) {
		it.Suggestion = &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestReply, Text: "On it", At: late.Add(time.Hour)}
	})
	alertClockPast(t, late)
	on, hub := newAlertWiring(t, "on", st)
	collectAlertThings(t, on, alertThing("newer", assistant.KindDM, "100", nil))
	if mark := storedAlertItem(t, st, "newer", alertDecided("100")).NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSent {
		t.Fatalf("newer: decided %s/%s, want sent", mark.Outcome(), mark.Reason())
	}
	for _, thread := range []string{"late", "drafted-since"} {
		if mark := storedAlertItem(t, st, thread, alertDecided("100")).NeedsYouAlert; mark.Outcome() != inboxcontext.NeedsYouAlertSkipped || mark.Reason() != inboxcontext.NeedsYouAlertOld {
			t.Errorf("%s: decided %s/%s after the mode changed, want skipped/old", thread, mark.Outcome(), mark.Reason())
		}
	}
	if pushes := hub.alerts(); len(pushes) != 1 {
		raw, _ := json.Marshal(pushes)
		t.Fatalf("the mode change pushed %s, want the one message that arrived after it", raw)
	}
	if mode, since, _ := keptAlertPeriod(t, st); mode != inboxcontext.NeedsYouAlertModeOn || !since.After(late) {
		t.Fatalf("after the mode changed the store keeps %q since %s, want on since the third assistant's start", mode, since)
	}
}
