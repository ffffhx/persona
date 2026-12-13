package assistant

import (
	"context"
	"slices"
	"time"
)

// currentOccurrence returns only the most recent eligible cycle. A first-ever task without an
// arming timestamp has no evidence that it existed at a past time; keep the legacy two-minute lookback.
func currentOccurrence(t Task, now time.Time, loc *time.Location) time.Time {
	if !t.calendar() {
		if t.At.After(now) || t.At.IsZero() {
			return time.Time{}
		}
		switch t.Repeat {
		case repeatOnce:
			return t.At
		case repeatInterval:
			if t.EveryMinutes < minEvery || t.EveryMinutes > maxEvery {
				return time.Time{}
			}
			step := time.Duration(t.EveryMinutes) * time.Minute
			return now.Add(-(now.Sub(t.At) % step))
		}
		return time.Time{}
	}
	last := t.LastRun
	if t.ArmedAt.After(last) {
		last = t.ArmedAt
	}
	if last.IsZero() {
		last = t.CreatedAt
	}
	if last.IsZero() {
		last = now.Add(-2 * time.Minute)
	}
	nextAfter := func(at time.Time) time.Time { return nextRun(t, at, loc) }
	if t.Repeat == repeatCron {
		rule, err := parseCron(t.Cron)
		if err != nil {
			return time.Time{}
		}
		nextAfter = func(at time.Time) time.Time { return rule.next(at, loc) }
	}
	// Search for the predecessor of now using the monotone next-after function.
	// Even years of downtime on a five-minute cron take logarithmically many
	// lookups, and a monthly or leap-day occurrence still produces an expiry.
	due := nextAfter(last)
	if due.IsZero() || due.After(now) {
		return time.Time{}
	}
	upper := now
	for upper.Sub(due) > time.Minute {
		probe := due.Add(upper.Sub(due) / 2)
		if n := nextAfter(probe); !n.IsZero() && !n.After(now) {
			due = n
		} else {
			upper = probe
		}
	}
	if n := nextAfter(due); !n.IsZero() && !n.After(now) {
		due = n
	}
	return due
}

func expiredCatchup(t *Task, due, now time.Time, reason string) ScheduleRun {
	t.clearPendingCatchup()
	t.ended(runSkipped, reason, t.LastRun)
	return ScheduleRun{Kind: t.kind(), RefID: t.ID, Title: t.label(), Due: due.UTC(), At: now.UTC(), Status: runSkipped, Error: reason, of: t.LastRun}
}

const (
	codeRuntimeAway               = "runtime_away"
	catchupRuntimeAwayMaxAttempts = 4
)

func catchupRuntimeAwayBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return catchupSpacing
	}
	shift := min(attempt-1, 3)
	return catchupSpacing << shift
}

func (sc *schedule) catchupAwayWaitingLocked(id string, due, now time.Time) bool {
	st, ok := sc.catchupAway[id]
	if !ok {
		return false
	}
	if !st.due.Equal(due) {
		delete(sc.catchupAway, id)
		return false
	}
	return now.Before(st.retryAt)
}

func (s *Service) clearCatchupAway(id string) {
	s.sched.mu.Lock()
	delete(s.sched.catchupAway, id)
	s.sched.mu.Unlock()
}

// deferUnstarted covers the race where connectivity changes after runDue took its snapshot,
// or a busy launcher explicitly refused admission. An accepted or ambiguous send never enters here.
func (s *Service) deferUnstarted(ctx context.Context, original Task, due, admitted time.Time) bool {
	return s.deferUnstartedWithBackoff(ctx, original, due, admitted, false)
}

// deferCatchupRuntimeAway re-queues a catch-up occurrence when a runtime is momentarily away
// right after machine wake, using bounded exponential backoff within CatchupDeadline.
func (s *Service) deferCatchupRuntimeAway(ctx context.Context, original Task, due, admitted time.Time) bool {
	return s.deferUnstartedWithBackoff(ctx, original, due, admitted, true)
}

func (s *Service) deferUnstartedWithBackoff(ctx context.Context, original Task, due, admitted time.Time, runtimeAway bool) bool {
	loc := s.location(ctx)
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return false
	}
	i := sc.indexLocked(original.ID)
	if i < 0 {
		sc.mu.Unlock()
		return false
	}
	t := sc.tasks[i]
	if !t.Enabled || t.Repeat == repeatOnce || !t.LastRun.Equal(admitted) ||
		t.Repeat != original.Repeat || t.Time != original.Time || t.Cron != original.Cron ||
		!slices.Equal(t.Weekdays, original.Weekdays) || !t.At.Equal(original.At) || t.ArmedAt.After(due) {
		sc.mu.Unlock()
		return false
	}
	end := due.Add(time.Duration(t.catchupWindowMinutes()) * time.Minute)
	if next := t.next(due, loc); !next.IsZero() && next.Before(end) {
		end = next
	}
	if !admitted.Before(end) {
		delete(sc.catchupAway, t.ID)
		sc.mu.Unlock()
		return false
	}
	var awayState catchupAwayState
	if runtimeAway {
		prev := sc.catchupAway[t.ID]
		attempts := 1
		if prev.due.Equal(due) {
			attempts = prev.attempts + 1
		}
		if attempts > catchupRuntimeAwayMaxAttempts {
			delete(sc.catchupAway, t.ID)
			sc.mu.Unlock()
			return false
		}
		retryAt := admitted.Add(catchupRuntimeAwayBackoff(attempts)).UTC()
		if !retryAt.Before(end) {
			delete(sc.catchupAway, t.ID)
			sc.mu.Unlock()
			return false
		}
		awayState = catchupAwayState{due: due.UTC(), attempts: attempts, retryAt: retryAt}
	}
	t.CatchupDeadline, t.ScheduledFor = end.UTC(), due.UTC()
	t.ended("pending_catchup", "", admitted)
	tasks := slices.Clone(sc.tasks)
	tasks[i] = t
	err = s.saveLocked(sc, tasks)
	if err == nil && runtimeAway {
		if sc.catchupAway == nil {
			sc.catchupAway = map[string]catchupAwayState{}
		}
		sc.catchupAway[t.ID] = awayState
	}
	sc.mu.Unlock()
	if err != nil {
		return false
	}
	s.broadcastSchedule()
	return true
}
