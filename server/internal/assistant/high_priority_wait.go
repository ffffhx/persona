package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// highPriorityWaitAfter is how long a high-priority to-do may sit in one wait with no Agent working under it before
// its supervisor is asked, once, whether a part that does not depend on the blocker is still undispatched.
const highPriorityWaitAfter = 30 * time.Minute

// highPriorityWaitSweepEvery bounds the inventory and session-list reads. Delivery dedup is independent of this
// in-process throttle and lives in the durable supervision fingerprint history, as for sigStaleTodo.
const highPriorityWaitSweepEvery = time.Minute

// phaseWake reports the kinds that are told once per phase of a to-do's state: the phase key is the fingerprint, so
// the same phase is never repeated across sweeps, digest windows or restarts, and a new phase is told again.
func phaseWake(kind string) bool { return kind == sigStaleTodo || kind == sigHighPriorityWait }

// highPriorityWaitPhase is the pure reading of one to-do: whether it is a high-priority to-do in a wait, when that
// wait began, and the key naming that stretch. It reads no store and no session.
//
// A wait is, in this order of evidence: the supervisor's park, the runtime wait its Agent reported (phase waiting
// with a wait state), and the structured waiting-on state on the to-do. The stretch begins at the earliest of the
// park run and the runtime wait, so a supervisor who answers the wake by parking the same wait again, or a park
// placed on top of a reported wait, stays in the same stretch and is not woken a second time. The structured
// waiting-on state records no start, so it counts from the to-do's last update (which can only postpone the wake)
// and its key is the wait's own kind and text.
func highPriorityWaitPhase(t Todo) (since time.Time, key string, ok bool) {
	if t.Priority != db.PriorityHigh || t.DoneAt != nil || t.Cancelled() || t.closedForGood() {
		return time.Time{}, "", false
	}
	if isAskTodo(t.ID) || t.isConcern() || t.ItemType == db.ItemTypePersonal || t.SomedayUntil != nil {
		return time.Time{}, "", false
	}
	if at := parkRunStart(t.Supervision); !at.IsZero() {
		since = at
	}
	if t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil && !t.runtimeAt.IsZero() &&
		(since.IsZero() || t.runtimeAt.Before(since)) {
		since = t.runtimeAt
	}
	if !since.IsZero() {
		return since, "wait@" + since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano), true
	}
	if t.WaitingKind != "" && !t.UpdatedAt.IsZero() {
		return t.UpdatedAt, "waiting_on@" + t.WaitingKind + "|" + strings.TrimSpace(t.WaitingOn), true
	}
	return time.Time{}, "", false
}

// parkRunStart is when the current run of consecutive parks began; zero when v is not parked. Parking the same task
// again extends the run rather than starting a new one.
func parkRunStart(v *Supervision) time.Time {
	if v.parking() == nil {
		return time.Time{}
	}
	var at time.Time
	for i := len(v.Reviews) - 1; i >= 0 && v.Reviews[i].Verdict == reviewParked; i-- {
		at = v.Reviews[i].At
	}
	return at
}

// highPriorityWaitDue is the pure age decision on top of highPriorityWaitPhase.
func highPriorityWaitDue(t Todo, now time.Time) (key string, minutes int, ok bool) {
	since, key, ok := highPriorityWaitPhase(t)
	if !ok || now.Sub(since) < highPriorityWaitAfter {
		return "", 0, false
	}
	return key, int(now.Sub(since).Minutes()), true
}

// highPriorityWaitReason is the wait's own words for the digest line, shortest evidence first.
func highPriorityWaitReason(t Todo) string {
	if p := t.Supervision.parked(); p != nil && p.Reason != "" {
		return p.Reason
	}
	if t.WaitState != nil && t.WaitState.Reason != "" {
		return clip(oneLine(t.WaitState.Reason), 200)
	}
	return clip(oneLine(t.WaitingOn), 200)
}

// sessionRowWorking reports whether a session row has a turn starting or running. Background work that only waits
// (a sleep or a poll, #6045) is not work on the task.
func sessionRowWorking(c proto.Session) bool {
	if c.Starting || c.Status == proto.StatusWorking {
		return true
	}
	return c.State == proto.StateWorking && !c.BackgroundWaiting
}

// todosHaveWorkingAgent reports whether any active Agent linked to tasks has a working session in lists. known is
// false when a machine one of them is on did not answer: no evidence is not "nobody works".
func todosHaveWorkingAgent(tasks []Todo, lists map[string][]proto.Session, reached map[string]bool) (working, known bool) {
	known = true
	for _, t := range tasks {
		if !reached[t.ID] {
			known = false
			continue
		}
		for _, a := range t.Agents {
			if !a.active() {
				continue
			}
			for _, c := range lists[a.MachineID] {
				if c.SessionID == a.SessionID && sessionRowWorking(c) {
					return true, true
				}
			}
		}
	}
	return false, known
}

// highPriorityWaitUnder is t with its open part_of children: the work "under" a to-do for this rule. A part already
// dispatched as a child and being worked on means the supervisor has nothing to recheck.
func highPriorityWaitUnder(t Todo, open []Todo) []Todo {
	out := []Todo{t}
	for _, c := range open {
		if c.PartOf == t.ID && c.ID != t.ID {
			out = append(out, c)
		}
	}
	return out
}

// highPriorityWaitIdle reads the sessions of t and its open children. idle is true only when every machine answered
// and no linked Agent is working and no start is queued.
func (s *Service) highPriorityWaitIdle(ctx context.Context, t Todo, open []Todo) (idle, known bool) {
	under := highPriorityWaitUnder(t, open)
	queued, err := s.staleQueuedTodoIDs(ctx)
	if err != nil {
		return false, false
	}
	for _, u := range under {
		if queued[u.ID] {
			return false, true // a queued start is an Agent about to work
		}
	}
	lists, reached := s.agentSessionLists(ctx, under)
	working, known := todosHaveWorkingAgent(under, lists, reached)
	return known && !working, known
}

// sweepHighPriorityWaits asks the supervisor of each high-priority to-do that has waited past highPriorityWaitAfter
// with no Agent working under it to recheck it once. It never dispatches an Agent, ends the wait or changes the
// to-do; the durable fingerprint tells one stretch of waiting once (phaseWake).
func (s *Service) sweepHighPriorityWaits(ctx context.Context, now time.Time) {
	s.supervise.staleTodoMu.Lock()
	if last := s.supervise.lastHighPriorityWaitSweep; !last.IsZero() && now.After(last) && now.Sub(last) < highPriorityWaitSweepEvery {
		s.supervise.staleTodoMu.Unlock()
		return
	}
	s.supervise.lastHighPriorityWaitSweep = now
	s.supervise.staleTodoMu.Unlock()

	open := s.staleOpenTodos()
	var cfg Settings
	loaded := false
	for _, t := range open {
		key, minutes, ok := highPriorityWaitDue(t, now)
		if !ok {
			continue
		}
		if idle, _ := s.highPriorityWaitIdle(ctx, t, open); !idle {
			continue
		}
		if !loaded {
			cfg, loaded = s.settings(ctx), true
		}
		s.signal(superviseSignal{
			Todo:    t.ID,
			Kind:    sigHighPriorityWait,
			Key:     key,
			Minutes: minutes,
			Detail:  highPriorityWaitReason(t),
			To:      s.todoReadySupervisor(ctx, cfg, t),
		})
	}
}

// highPriorityWaitDigestEntry rechecks a queued signal before delivery: the same stretch of waiting must still be
// current and still have nobody working under it. An unreadable session list keeps the signal for a later try.
func (s *Service) highPriorityWaitDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return prompts.SuperviseEntry{}, false, false
	}
	now := time.Now()
	key, minutes, ok := highPriorityWaitDue(t, now)
	if !ok || key != g.Key {
		return prompts.SuperviseEntry{}, false, false
	}
	idle, known := s.highPriorityWaitIdle(ctx, t, s.staleOpenTodos())
	if !known {
		return prompts.SuperviseEntry{}, false, true
	}
	if !idle {
		return prompts.SuperviseEntry{}, false, false
	}
	var doneWhen []string
	if t.Supervision != nil {
		doneWhen = t.Supervision.DoneWhen
	}
	e := prompts.SuperviseEntry{
		ID: t.ID, Title: t.Title, Kind: sigHighPriorityWait, Detail: highPriorityWaitReason(t), Minutes: minutes,
		DoneWhen: doneWhen, Link: todoLink(web, t.ID), Quiet: t.Quiet,
	}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}
