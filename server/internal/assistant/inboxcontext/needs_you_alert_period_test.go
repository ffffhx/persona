package inboxcontext

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// periodStore is the assistant's settings as these tests need them: one map every process of a test shares, the
// reads and writes counted, and either made to fail or not to answer. Like the database, it does nothing for a
// context that has ended: a call that is not answered ends when its context does, with the context's error.
type periodStore struct {
	kept              map[string][]byte
	reads, writes     int
	failRead, failPut bool
	slowRead, slowPut bool
}

func newPeriodStore() *periodStore { return &periodStore{kept: map[string][]byte{}} }

func (s *periodStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.reads++
	if s.slowRead {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.failRead {
		return false, errors.New("the store cannot be read")
	}
	raw, ok := s.kept[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *periodStore) PutSetting(ctx context.Context, key string, v any) error {
	s.writes++
	if s.slowPut {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.failPut {
		return errors.New("the store cannot be written")
	}
	raw, err := json.Marshal(v)
	s.kept[key] = raw
	return err
}

// period is what the store keeps of the alert's period, nil when it keeps nothing.
func (s *periodStore) period(t *testing.T) *needsYouAlertPeriod {
	t.Helper()
	raw, ok := s.kept[NeedsYouAlertPeriodKey]
	if !ok {
		return nil
	}
	var p needsYouAlertPeriod
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("the period kept %s: %v", raw, err)
	}
	return &p
}

// alertProcess is one process of the assistant in these tests: a period of its own, nothing carried in memory
// from the process before it, over the store they share. started is when it started; wait, when set, is all the
// time its start has for the store (the assistant's start has NeedsYouAlertPeriodWait).
type alertProcess struct {
	t       *testing.T
	st      *periodStore
	mode    string
	started time.Time
	wait    time.Duration
	period  NeedsYouAlertPeriod
}

func startAlertProcess(t *testing.T, st *periodStore, mode string, started time.Time) *alertProcess {
	return &alertProcess{t: t, st: st, mode: mode, started: started}
}

// starts settles the period as the assistant does when it starts, and answers when the period began.
func (p *alertProcess) starts() time.Time {
	p.t.Helper()
	ctx := context.Background()
	if p.wait > 0 {
		bounded, cancel := context.WithTimeout(ctx, p.wait)
		defer cancel()
		ctx = bounded
	}
	return p.period.Since(ctx, p.st, p.mode, p.started, p.started.Add(time.Second), p.t.Logf)
}

// stops is the process stopping in an orderly way at at.
func (p *alertProcess) stops(at time.Time) {
	p.period.Stops(context.Background(), p.st, at, p.t.Logf)
}

// decides runs one pass of the process over an inbox that holds one direct chat whose newest message arrived at
// arrived and was sorted into "Needs you" only now, and answers the decision and the pushes asked for.
func (p *alertProcess) decides(arrived time.Time) (NeedsYouAlertMark, int) {
	p.t.Helper()
	b := newAlertBook(p.t, p.mode, "")
	b.born = p.starts()
	b.put(alertChat("dm", "larkx", "dm", func(it *alertItem) { it.updatedAt = arrived }))
	return b.decided("dm", "100"), len(b.pushes)
}

// The rule a process goes on with a kept period by: the same mode, the times in order, and a start no later than
// NeedsYouAlertPeriodGap after the process before it was last there.
func TestNeedsYouAlertPeriodContinues(t *testing.T) {
	since := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	seen := since.Add(3 * time.Hour)
	for _, c := range []struct {
		name               string
		kept, mode         string
		since, seen, start time.Time
		want               bool
	}{
		{"the same mode, started a minute later", "on", "on", since, seen, seen.Add(time.Minute), true},
		{"started exactly the gap later", "record", "record", since, seen, seen.Add(NeedsYouAlertPeriodGap), true},
		{"started at the very time it was last there", "on", "on", since, seen, seen, true},
		{"last there when the period began", "on", "on", since, since, since.Add(time.Minute), true},
		{"started a second past the gap", "on", "on", since, seen, seen.Add(NeedsYouAlertPeriodGap + time.Second), false},
		{"record, then on", "record", "on", since, seen, seen.Add(time.Minute), false},
		{"on, then record", "on", "record", since, seen, seen.Add(time.Minute), false},
		{"the alert off, a period of no mode kept", "", "", since, seen, seen.Add(time.Minute), false},
		{"nothing kept", "", "on", time.Time{}, time.Time{}, seen, false},
		{"no time it began", "on", "on", time.Time{}, seen, seen.Add(time.Minute), false},
		{"no time it was last there", "on", "on", since, time.Time{}, since.Add(time.Minute), false},
		{"last there after this process started", "on", "on", since, seen, seen.Add(-time.Second), false},
		{"last there before the period began", "on", "on", since, since.Add(-time.Second), since.Add(time.Minute), false},
		{"began after this process started", "on", "on", since, since, since.Add(-time.Minute), false},
	} {
		if got := NeedsYouAlertPeriodContinues(c.kept, c.mode, c.since, c.seen, c.start); got != c.want {
			t.Errorf("%s: continues %v, want %v", c.name, got, c.want)
		}
	}
}

// Turned on, off for a moment in which nothing comes into the inbox, and on again: three processes over one
// store. The process that starts with the alert off ends the period there and then, so the third one begins a
// new period however soon it starts, and a message that arrived while the alert was off stays quiet.
func TestNeedsYouAlertPeriodEndsWhenTheAlertIsOff(t *testing.T) {
	st := newPeriodStore()
	t0 := time.Now().Add(-2 * time.Hour)

	first := startAlertProcess(t, st, NeedsYouAlertModeOn, t0)
	if since := first.starts(); !since.Equal(t0) {
		t.Fatalf("the first process's period began at %s, want its start %s", since, t0)
	}
	first.stops(t0.Add(time.Hour))

	off := startAlertProcess(t, st, NeedsYouAlertModeOff, t0.Add(time.Hour+10*time.Second))
	if since := off.starts(); !since.IsZero() {
		t.Fatalf("a process with the alert off has a period that began at %s", since)
	}
	if kept := st.period(t); kept == nil || *kept != (needsYouAlertPeriod{}) {
		t.Fatalf("the process with the alert off left %+v, want the period ended as it started", kept)
	}
	off.stops(t0.Add(time.Hour + 50*time.Second)) // no inbox change while it ran
	if kept := st.period(t); *kept != (needsYouAlertPeriod{}) {
		t.Fatalf("stopping with the alert off wrote %+v", kept)
	}

	arrived := t0.Add(time.Hour + 30*time.Second) // while the alert was off
	again := startAlertProcess(t, st, NeedsYouAlertModeOn, t0.Add(time.Hour+time.Minute))
	if since := again.starts(); !since.Equal(again.started) {
		t.Fatalf("turned on again a minute after the first process stopped, the period began at %s, want this start %s", since, again.started)
	}
	mark, pushes := again.decides(arrived)
	if mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertOld || pushes != 0 {
		t.Fatalf("a message that arrived while the alert was off: decided %s/%s with %d pushes, want skipped/old and none", mark.Outcome(), mark.Reason(), pushes)
	}
}

// The alert on, then off in a process whose store does not answer as it starts, then on again within the gap:
// three processes over one store that, like the database, does nothing for a context that has ended. The read may
// not use up the time the write needs, and an end that could not be written as the process started is written as
// it stops, once; a message that arrived while the alert was off stays quiet either way. The last case is the
// limit written down: a store that takes no write until the process has stopped keeps the period.
func TestNeedsYouAlertPeriodEndIsOwedUntilTheStoreTakesIt(t *testing.T) {
	const wait = 500 * time.Millisecond // all the time the start of the process with the alert off has for the store
	t0 := time.Now().Add(-2 * time.Hour)
	offAt, arrived, againAt := t0.Add(time.Hour+10*time.Second), t0.Add(time.Hour+30*time.Second), t0.Add(time.Hour+time.Minute)
	turnedOn := func(t *testing.T) *periodStore { // the alert on for an hour, stopped in an orderly way
		t.Helper()
		st := newPeriodStore()
		first := startAlertProcess(t, st, NeedsYouAlertModeOn, t0)
		first.starts()
		first.stops(t0.Add(time.Hour))
		return st
	}
	turnedOff := func(t *testing.T, st *periodStore) *alertProcess {
		t.Helper()
		off := startAlertProcess(t, st, NeedsYouAlertModeOff, offAt)
		off.wait = wait
		began := time.Now()
		if since := off.starts(); !since.IsZero() {
			t.Fatalf("a process with the alert off has a period that began at %s", since)
		}
		if took := time.Since(began); took >= NeedsYouAlertPeriodWait {
			t.Fatalf("starting waited %s for the store, given %s", took, wait)
		}
		return off
	}
	staysQuiet := func(t *testing.T, st *periodStore) {
		t.Helper()
		if kept := st.period(t); kept == nil || *kept != (needsYouAlertPeriod{}) {
			t.Fatalf("the store keeps %+v, want the period ended", kept)
		}
		again := startAlertProcess(t, st, NeedsYouAlertModeOn, againAt)
		if since := again.starts(); !since.Equal(againAt) {
			t.Fatalf("turned on again, the period began at %s, want this start %s", since, againAt)
		}
		mark, pushes := again.decides(arrived)
		if mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertOld || pushes != 0 {
			t.Fatalf("a message that arrived while the alert was off: decided %s/%s with %d pushes, want skipped/old and none", mark.Outcome(), mark.Reason(), pushes)
		}
	}

	t.Run("the read is not answered, the write is: ended as it starts, nothing more as it stops", func(t *testing.T) {
		st := turnedOn(t)
		st.slowRead = true
		off := turnedOff(t, st)
		st.slowRead = false
		if kept := st.period(t); kept == nil || *kept != (needsYouAlertPeriod{}) {
			t.Fatalf("the read took the time the write needed: the store keeps %+v, want the period ended", kept)
		}
		writes := st.writes
		off.stops(offAt.Add(40 * time.Second))
		if st.writes != writes {
			t.Fatalf("stopping wrote %d more times after the end was kept", st.writes-writes)
		}
		staysQuiet(t, st)
	})
	t.Run("neither is answered as it starts: ended as it stops, once", func(t *testing.T) {
		st := turnedOn(t)
		st.slowRead, st.slowPut = true, true
		off := turnedOff(t, st)
		if kept := st.period(t); kept == nil || kept.Mode != NeedsYouAlertModeOn {
			t.Fatalf("the store that answered nothing keeps %+v, want the period as the first process left it", kept)
		}
		st.slowRead, st.slowPut = false, false // the store answers again while the process runs
		off.stops(offAt.Add(40 * time.Second))
		writes := st.writes
		off.stops(offAt.Add(41 * time.Second))
		if st.writes != writes {
			t.Fatalf("stopping wrote %d more times after the end was kept", st.writes-writes)
		}
		staysQuiet(t, st)
	})
	t.Run("never turned on: nothing is written as it starts or as it stops", func(t *testing.T) {
		st := newPeriodStore()
		off := turnedOff(t, st)
		off.stops(offAt.Add(40 * time.Second))
		if st.writes != 0 || st.period(t) != nil {
			t.Fatalf("an assistant that never ran the alert wrote %d times and keeps %+v", st.writes, st.period(t))
		}
	})
	t.Run("limit: no write is taken until the process has stopped, and the period goes on", func(t *testing.T) {
		st := turnedOn(t)
		st.failPut = true
		off := turnedOff(t, st)
		off.stops(offAt.Add(40 * time.Second))
		st.failPut = false
		again := startAlertProcess(t, st, NeedsYouAlertModeOn, againAt)
		mark, pushes := again.decides(arrived)
		if since := again.starts(); !since.Equal(t0) || mark.Outcome() != NeedsYouAlertSent || pushes != 1 {
			t.Fatalf("the period began at %s, decided %s/%s with %d pushes: this limit is written down as going on from %s, sent with one push",
				since, mark.Outcome(), mark.Reason(), pushes, t0)
		}
	})
}

// An orderly restart in the same mode goes on with the period: a message that arrived before the restart and is
// sorted into "Needs you" after it is decided like any other. Without the period it was old.
func TestNeedsYouAlertPeriodGoesOnAcrossAnOrderlyRestart(t *testing.T) {
	for _, mode := range []string{NeedsYouAlertModeOn, NeedsYouAlertModeRecord} {
		t.Run(mode, func(t *testing.T) {
			st := newPeriodStore()
			t0 := time.Now().Add(-2 * time.Hour)
			first := startAlertProcess(t, st, mode, t0)
			first.starts()
			first.stops(t0.Add(time.Hour))
			arrived := t0.Add(time.Hour - 5*time.Second) // before the restart

			next := startAlertProcess(t, st, mode, t0.Add(time.Hour+3*time.Minute))
			if since := next.starts(); !since.Equal(t0) {
				t.Fatalf("the period began at %s, want the first process's %s", since, t0)
			}
			mark, pushes := next.decides(arrived)
			wantOutcome, wantPushes := NeedsYouAlertRecorded, 0
			if mode == NeedsYouAlertModeOn {
				wantOutcome, wantPushes = NeedsYouAlertSent, 1
			}
			if mark.Outcome() != wantOutcome || mark.Reason() != NeedsYouAlertDM || pushes != wantPushes {
				t.Fatalf("decided %s/%s with %d pushes, want %s/dm with %d", mark.Outcome(), mark.Reason(), pushes, wantOutcome, wantPushes)
			}
			if kept := st.period(t); kept == nil || kept.Mode != mode || !kept.Since.Equal(t0) || !kept.Seen.After(next.started) {
				t.Fatalf("the period kept is %+v, want the first one's, seen by this process", kept)
			}
			// What arrived before the period began stays old.
			if mark, pushes := next.decides(t0.Add(-time.Minute)); mark.Reason() != NeedsYouAlertOld || pushes != 0 {
				t.Fatalf("a message from before the period: decided %s/%s with %d pushes, want skipped/old", mark.Outcome(), mark.Reason(), pushes)
			}
		})
	}
}

// Where a new period begins: the first time the alert runs, a changed mode, a start that is too late, times out of
// order, and a store that cannot be read. In each, a message that arrived before this process started is old.
func TestNeedsYouAlertPeriodBeginsAnew(t *testing.T) {
	t0 := time.Now().Add(-3 * time.Hour)
	stopped := t0.Add(time.Hour)
	for _, c := range []struct {
		name    string
		before  func(st *periodStore) // what the processes before left
		started time.Time
	}{
		{"the first time the alert runs", func(*periodStore) {}, stopped.Add(time.Minute)},
		{"record, then on", func(st *periodStore) {
			p := startAlertProcess(t, st, NeedsYouAlertModeRecord, t0)
			p.starts()
			p.stops(stopped)
		}, stopped.Add(time.Minute)},
		{"started later than the gap after an orderly stop", func(st *periodStore) {
			p := startAlertProcess(t, st, NeedsYouAlertModeOn, t0)
			p.starts()
			p.stops(stopped)
		}, stopped.Add(NeedsYouAlertPeriodGap + time.Minute)},
		{"the process before went away without stopping, longer ago than the gap", func(st *periodStore) {
			startAlertProcess(t, st, NeedsYouAlertModeOn, t0).starts() // the time it started is all it left
		}, stopped.Add(time.Minute)},
		{"last there after this process started", func(st *periodStore) {
			_ = st.PutSetting(context.Background(), NeedsYouAlertPeriodKey, needsYouAlertPeriod{Mode: NeedsYouAlertModeOn, Since: t0, Seen: stopped.Add(time.Hour)})
		}, stopped.Add(time.Minute)},
		{"last there before the period began", func(st *periodStore) {
			_ = st.PutSetting(context.Background(), NeedsYouAlertPeriodKey, needsYouAlertPeriod{Mode: NeedsYouAlertModeOn, Since: stopped, Seen: t0})
		}, stopped.Add(time.Minute)},
		{"the store cannot be read", func(st *periodStore) {
			p := startAlertProcess(t, st, NeedsYouAlertModeOn, t0)
			p.starts()
			p.stops(stopped)
			st.failRead = true
		}, stopped.Add(time.Minute)},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := newPeriodStore()
			c.before(st)
			p := startAlertProcess(t, st, NeedsYouAlertModeOn, c.started)
			if since := p.starts(); !since.Equal(c.started) {
				t.Fatalf("the period began at %s, want this process's start %s", since, c.started)
			}
			if kept := st.period(t); kept == nil || kept.Mode != NeedsYouAlertModeOn || !kept.Since.Equal(c.started) || kept.Seen.Before(c.started) {
				t.Fatalf("the period kept is %+v, want the new one", kept)
			}
			mark, pushes := p.decides(c.started.Add(-30 * time.Second))
			if mark.Outcome() != NeedsYouAlertSkipped || mark.Reason() != NeedsYouAlertOld || pushes != 0 {
				t.Fatalf("a message from before this start: decided %s/%s with %d pushes, want skipped/old and none", mark.Outcome(), mark.Reason(), pushes)
			}
		})
	}
}

// The two things the period cannot tell, written down as what happens. A process that went away without stopping
// is taken for an orderly restart when the next one starts within the gap of its start. A program that does not
// know the setting and ran in between for less than the gap is not seen: the period goes on, so what arrived
// while it ran is decided.
func TestNeedsYouAlertPeriodLimits(t *testing.T) {
	t0 := time.Now().Add(-2 * time.Hour)
	t.Run("gone without stopping, the next one starts within the gap of its start", func(t *testing.T) {
		st := newPeriodStore()
		startAlertProcess(t, st, NeedsYouAlertModeOn, t0).starts()
		next := startAlertProcess(t, st, NeedsYouAlertModeOn, t0.Add(10*time.Minute))
		if since := next.starts(); !since.Equal(t0) {
			t.Fatalf("the period began at %s, want it to go on from %s", since, t0)
		}
	})
	t.Run("an earlier version ran in between for less than the gap", func(t *testing.T) {
		st := newPeriodStore()
		first := startAlertProcess(t, st, NeedsYouAlertModeOn, t0)
		first.starts()
		first.stops(t0.Add(time.Hour))
		// The earlier version runs for ten minutes and leaves the setting as it was.
		back := startAlertProcess(t, st, NeedsYouAlertModeOn, t0.Add(time.Hour+10*time.Minute))
		mark, pushes := back.decides(t0.Add(time.Hour + 5*time.Minute))
		if mark.Outcome() != NeedsYouAlertSent || pushes != 1 {
			t.Fatalf("decided %s/%s with %d pushes: this limit is written down as sent with one push", mark.Outcome(), mark.Reason(), pushes)
		}
	})
}

// A process settles the period once and answers from memory after that. With the alert off it writes only when
// there is a period to end, so an assistant that never ran the alert writes nothing; one that cannot read the
// setting ends whatever is there. Stopping writes for a settled period alone. Without a store the period begins
// with the process.
func TestNeedsYouAlertPeriodIsSettledOnce(t *testing.T) {
	t0 := time.Now().Add(-time.Hour)
	st := newPeriodStore()
	p := startAlertProcess(t, st, NeedsYouAlertModeRecord, t0)
	for range 3 {
		if since := p.starts(); !since.Equal(t0) {
			t.Fatalf("the period began at %s, want %s", since, t0)
		}
	}
	if st.reads != 1 || st.writes != 1 {
		t.Fatalf("settling read the store %d times and wrote it %d times, want once each", st.reads, st.writes)
	}
	// A mode that changes while the process runs is settled again, and its period begins then, not at the start.
	now := t0.Add(20 * time.Minute)
	if since := p.period.Since(context.Background(), st, NeedsYouAlertModeOn, t0, now, t.Logf); !since.Equal(now) {
		t.Fatalf("after the mode changed the period began at %s, want %s", since, now)
	}

	never := newPeriodStore()
	off := startAlertProcess(t, never, NeedsYouAlertModeOff, t0)
	off.starts()
	off.starts()
	off.stops(t0.Add(time.Minute))
	if never.reads != 1 || never.writes != 0 || never.period(t) != nil {
		t.Fatalf("an assistant that never ran the alert read %d times and wrote %d times (%+v), want one read and nothing written", never.reads, never.writes, never.period(t))
	}

	unreadable := newPeriodStore()
	_ = unreadable.PutSetting(context.Background(), NeedsYouAlertPeriodKey, needsYouAlertPeriod{Mode: NeedsYouAlertModeOn, Since: t0, Seen: t0})
	unreadable.failRead = true
	startAlertProcess(t, unreadable, NeedsYouAlertModeOff, t0.Add(time.Minute)).starts()
	if kept := unreadable.period(t); kept == nil || *kept != (needsYouAlertPeriod{}) {
		t.Fatalf("with the alert off and the setting unreadable, %+v is left, want the period ended", kept)
	}

	unsettled := newPeriodStore()
	startAlertProcess(t, unsettled, NeedsYouAlertModeOn, t0).stops(t0.Add(time.Minute))
	if unsettled.reads != 0 || unsettled.writes != 0 {
		t.Fatalf("a process that settled no period touched the store as it stopped: %d reads, %d writes", unsettled.reads, unsettled.writes)
	}

	var none NeedsYouAlertPeriod
	if since := none.Since(context.Background(), nil, NeedsYouAlertModeOn, t0, t0.Add(time.Second), t.Logf); !since.Equal(t0) {
		t.Fatalf("without a store the period began at %s, want the process's start %s", since, t0)
	}
	none.Stops(context.Background(), nil, t0.Add(time.Minute), t.Logf)

	// A store that cannot be written does not stop the alert: the period is this process's.
	unwritable := newPeriodStore()
	unwritable.failPut = true
	if since := startAlertProcess(t, unwritable, NeedsYouAlertModeOn, t0).starts(); !since.Equal(t0) {
		t.Fatalf("with a store that cannot be written the period began at %s, want %s", since, t0)
	}
}

// A pass asks when the period began only when it has something to decide, once, and without the inbox's lock.
func TestNeedsYouAlertPassAsksForThePeriodOnlyWhenSomethingIsDue(t *testing.T) {
	b := newAlertBook(t, "record", "")
	b.pass() // an empty inbox
	if b.sinceAsked != 0 {
		t.Fatalf("a pass with nothing to decide asked for the period %d times", b.sinceAsked)
	}
	b.put(alertChat("dm", "larkx", "dm", nil), alertChat("other", "larkx", "dm", nil))
	if b.sinceAsked != 1 {
		t.Fatalf("a pass that decided two items asked for the period %d times, want once", b.sinceAsked)
	}
	b.pass() // both decided already
	if b.sinceAsked != 1 {
		t.Fatalf("a pass with nothing left to decide asked for the period: %d times in all", b.sinceAsked)
	}
}
