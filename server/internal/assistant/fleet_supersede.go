package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// supersededWait reports whether a session's stale needs-you wait is overtaken by its
// to-do's lifecycle (#33597).
//
//   - closed: the to-do is done or cancelled. A failed start still open for a
//     retry (done_at set with a start error and no cancel marker) is not closed
//     for this purpose, so its failure path keeps projecting.
//   - detached: this session's own agent link was released or dismissed.
//   - hasSuccessor: another active agent now works the same open to-do (a
//     reassignment). A detached link without a successor is an orphaned task, not
//     a hand-off, and keeps its wait until the existing orphan handling settles it.
func supersededWait(closed, detached, hasSuccessor bool) bool {
	if closed {
		return true
	}
	return detached && hasSuccessor
}

// ownedAgent is one agent link a to-do's supersession projection needs. Active is
// false when the link was released or dismissed.
type ownedAgent struct {
	machine    string
	session    string
	active     bool
	releasedAt time.Time
}

// ownedTask is one to-do's lifecycle state and its agent links.
type ownedTask struct {
	closed   bool
	closedAt time.Time
	agents   []ownedAgent
}

// supersededCutoffs computes, per (machine, session) key, the latest close/release
// time that justifies supersession. A wait created at or before that cutoff is stale;
// a wait created after it is new activity (the owner resumed the old session after
// the close/hand-off) and stays visible.
//
// A session that actively owns a non-terminal to-do is protected: the same session
// can be reused across a closed history row and a current open task, and its live
// wait must not be suppressed by the old task's closure.
func supersededCutoffs(tasks []ownedTask) map[[2]string]time.Time {
	current := map[[2]string]bool{}
	for _, t := range tasks {
		if t.closed {
			continue
		}
		for _, a := range t.agents {
			if a.session != "" && a.active {
				current[[2]string{a.machine, a.session}] = true
			}
		}
	}
	out := map[[2]string]time.Time{}
	for _, t := range tasks {
		active := make([]ownedAgent, 0, len(t.agents))
		for _, a := range t.agents {
			if a.session != "" && a.active {
				active = append(active, a)
			}
		}
		for _, a := range t.agents {
			if a.session == "" {
				continue
			}
			key := [2]string{a.machine, a.session}
			if current[key] {
				continue
			}
			if !supersededWait(t.closed, !a.active, hasSuccessorAgent(a, active)) {
				continue
			}
			var cutoff time.Time
			if t.closed && t.closedAt.After(cutoff) {
				cutoff = t.closedAt
			}
			if !a.active && a.releasedAt.After(cutoff) {
				cutoff = a.releasedAt
			}
			if existing, ok := out[key]; !ok || cutoff.After(existing) {
				out[key] = cutoff
			}
		}
	}
	return out
}

// staleWait reports whether a wait timestamp is old enough to be hidden by a
// supersession cutoff. A zero cutoff treats the wait as stale.
func staleWait(cutoff, waitAt time.Time) bool {
	if cutoff.IsZero() {
		return true
	}
	return !waitAt.After(cutoff)
}

// freshActivity reports whether an activity timestamp is after the cutoff, i.e.
// new activity on the old session after the close/hand-off.
func freshActivity(cutoff, at time.Time) bool {
	return !cutoff.IsZero() && at.After(cutoff)
}

func hasSuccessorAgent(a ownedAgent, active []ownedAgent) bool {
	for _, b := range active {
		if b.machine != a.machine || b.session != a.session {
			return true
		}
	}
	return false
}

// downgradeNeedsYouState recomputes a session's unified state without the stale
// owner-wait triggers (pending cards and a blocked terminal), so a superseded
// session falls back to its real turn/host state instead of staying needs_you.
func downgradeNeedsYouState(sess proto.Session, seenAt time.Time) string {
	cleared := sess
	cleared.PendingInteractions = 0
	if cleared.Status == proto.StatusBlocked {
		return proto.StateIdle
	}
	return agentState(cleared, seenAt)
}

// supersededCutoffs maps the in-memory to-do book to supersession cutoffs
// (read-only, never loads the book on the hot path).
func (s *Service) supersededCutoffs() map[[2]string]time.Time {
	s.todos.mu.RLock()
	tasks := make([]ownedTask, 0, len(s.todos.todos))
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		agents := make([]ownedAgent, 0, len(t.Agents))
		for _, a := range t.Agents {
			active := a.ReleasedAt == nil && a.DismissedAt == nil
			var releasedAt time.Time
			if a.ReleasedAt != nil {
				releasedAt = *a.ReleasedAt
			} else if a.DismissedAt != nil {
				releasedAt = *a.DismissedAt
			}
			agents = append(agents, ownedAgent{
				machine:    a.MachineID,
				session:    a.SessionID,
				active:     active,
				releasedAt: releasedAt,
			})
		}
		var closedAt time.Time
		if t.DoneAt != nil {
			closedAt = *t.DoneAt
		}
		tasks = append(tasks, ownedTask{
			closed:   t.DoneAt != nil && !t.failedStart(),
			closedAt: closedAt,
			agents:   agents,
		})
	}
	s.todos.mu.RUnlock()
	return supersededCutoffs(tasks)
}
