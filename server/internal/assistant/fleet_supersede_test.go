package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupersededRule(t *testing.T) {
	cases := []struct {
		name      string
		closed    bool
		detached  bool
		successor bool
		want      bool
	}{
		{name: "done todo", closed: true, want: true},
		{name: "cancelled todo", closed: true, want: true},
		{name: "reassigned to a new active agent", detached: true, successor: true, want: true},
		{name: "released without successor stays", detached: true, want: false},
		{name: "active link keeps needs you", want: false},
		{name: "active link with a parallel worker keeps needs you", successor: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := supersededWait(tc.closed, tc.detached, tc.successor); got != tc.want {
				t.Fatalf("supersededWait(%v,%v,%v) = %v, want %v",
					tc.closed, tc.detached, tc.successor, got, tc.want)
			}
		})
	}
}

func TestSupersededKeysScenarios(t *testing.T) {
	const m = "box"
	has := func(cutoffs map[[2]string]time.Time, machine, session string) bool {
		_, ok := cutoffs[[2]string{machine, session}]
		return ok
	}
	t.Run("reassigned", func(t *testing.T) {
		cutoffs := supersededCutoffs([]ownedTask{{
			closed: false,
			agents: []ownedAgent{
				{machine: m, session: "old", active: false},
				{machine: m, session: "new", active: true},
			},
		}})
		if !has(cutoffs, m, "old") {
			t.Fatalf("reassigned old session must be superseded: %+v", cutoffs)
		}
		if has(cutoffs, m, "new") {
			t.Fatalf("the active successor must stay: %+v", cutoffs)
		}
	})
	t.Run("closed", func(t *testing.T) {
		cutoffs := supersededCutoffs([]ownedTask{{
			closed: true,
			agents: []ownedAgent{{machine: m, session: "done-agent", active: true}},
		}})
		if !has(cutoffs, m, "done-agent") {
			t.Fatalf("closed todo session must be superseded: %+v", cutoffs)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		cutoffs := supersededCutoffs([]ownedTask{{
			closed: true,
			agents: []ownedAgent{{machine: m, session: "cancel-agent", active: true}},
		}})
		if !has(cutoffs, m, "cancel-agent") {
			t.Fatalf("cancelled todo session must be superseded: %+v", cutoffs)
		}
	})
	t.Run("active open todo stays", func(t *testing.T) {
		cutoffs := supersededCutoffs([]ownedTask{{
			closed: false,
			agents: []ownedAgent{{machine: m, session: "active", active: true}},
		}})
		if has(cutoffs, m, "active") {
			t.Fatalf("active open todo session must stay: %+v", cutoffs)
		}
	})
	t.Run("detached without successor stays", func(t *testing.T) {
		cutoffs := supersededCutoffs([]ownedTask{{
			closed: false,
			agents: []ownedAgent{{machine: m, session: "orphan", active: false}},
		}})
		if has(cutoffs, m, "orphan") {
			t.Fatalf("detached link without a successor must stay: %+v", cutoffs)
		}
	})
	t.Run("reused on another open todo stays", func(t *testing.T) {
		cutoffs := supersededCutoffs([]ownedTask{
			{closed: true, agents: []ownedAgent{{machine: m, session: "reused", active: false}}},
			{closed: false, agents: []ownedAgent{{machine: m, session: "reused", active: true}}},
		})
		if has(cutoffs, m, "reused") {
			t.Fatalf("session actively owning another open todo must stay: %+v", cutoffs)
		}
	})
}

func TestDowngradeNeedsYouState(t *testing.T) {
	seen := time.Now()
	waiting := proto.Session{Status: proto.StatusBlocked, PendingInteractions: 1}
	if got := agentState(waiting, seen); got != proto.StateNeedsYou {
		t.Fatalf("precondition: agentState = %q, want needs_you", got)
	}
	if got := downgradeNeedsYouState(waiting, seen); got == proto.StateNeedsYou {
		t.Fatalf("downgradeNeedsYouState still reports needs_you: %q", got)
	}
	working := proto.Session{Status: proto.StatusWorking}
	if got := downgradeNeedsYouState(working, seen); got != proto.StateWorking {
		t.Fatalf("working state changed to %q", got)
	}
	blocked := proto.Session{Status: proto.StatusBlocked, UpdatedAt: seen.Add(-time.Hour)}
	if got := downgradeNeedsYouState(blocked, seen); got != proto.StateIdle {
		t.Fatalf("stale blocked downgrade = %q, want idle", got)
	}
}
