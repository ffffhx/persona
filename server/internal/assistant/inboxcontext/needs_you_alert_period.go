package inboxcontext

import (
	"context"
	"sync"
	"time"
)

// The needs-you alert's period. An item that waited in the inbox since before the alert ran is old and alerts
// nobody (NeedsYouAlertOld): turning the alert on must not ring for everything that is already there. "Before the
// alert ran" used to be "before this process started", so every restart also made old what arrived just before it
// and was sorted into "Needs you" just after it, and that message was never alerted for.
//
// The alert therefore runs in periods. A period begins when the alert is first turned on, when it is turned on
// again after it was off, when its mode changes (record to on rings for nothing the record-only run had seen), and
// when a process cannot show that it goes on where the one before it stopped. A process that can goes on with the
// period it finds: what arrived before its start is decided like any other message.
//
// The evidence is one setting of the assistant's (NeedsYouAlertPeriodKey): the mode, when the period began, and
// when the process running it was last there. A process settles the period as its work starts, which is once the
// hub has answered it (and a pass settles it when the assistant was not started that way), and writes the setting
// then and again when it stops in an orderly way. It goes on with the period it finds only when the mode is its
// own, the three times are in order (the period began, then that process was last there, then this one started)
// and it started no later than NeedsYouAlertPeriodGap after that process was last there. A process that starts
// with the alert off ends the period it finds as its work starts: turning the alert on again never goes on with
// it, however short the time it was off and whether or not anything came into the inbox meanwhile.
//
// Two things this cannot tell, and they are not the same:
//   - A process that went away without stopping in an orderly way leaves the time it started behind, not the time
//     it went away. When that is longer ago than NeedsYouAlertPeriodGap, the next process begins a new period: it
//     misses what arrived before its start and is sorted after it, as every restart used to, and it rings for
//     nothing it should not.
//   - A program that does not know this setting (an earlier version) leaves it as it was. When it ran in between
//     for less than NeedsYouAlertPeriodGap it is not seen: the period goes on, and what entered "Needs you" while
//     it ran is decided, and may ring, when this version is back. The same holds for a process with the alert off
//     that never reached the hub: its work never started, so it ended nothing.
//
// And one thing it refuses on purpose: a process that started before the one before it stopped (two running for a
// moment while one hands over to the other) finds times out of order and begins a new period.

// NeedsYouAlertPeriodKey is the assistant's setting that keeps the alert's period.
const NeedsYouAlertPeriodKey = "inbox_needs_you_alert_period"

// NeedsYouAlertPeriodGap is the longest a process may start after the one before it was last there and still go
// on with its period. Replacing the assistant's binary stops it for a few minutes; more than this is not a restart.
const NeedsYouAlertPeriodGap = 15 * time.Minute

// needsYouAlertPeriod is the stored form of the alert's period: the mode it runs in, when it began, and when the
// process running it last said it was there (as it started, and as it stopped). The zero value is no period: what
// a process with the alert off leaves.
type needsYouAlertPeriod struct {
	Mode  string    `json:"mode"`
	Since time.Time `json:"since"`
	Seen  time.Time `json:"seen"`
}

// NeedsYouAlertPeriodContinues says whether a process that started at started in mode goes on with the period
// kept. It does when the alert is not off, the period's mode is the same, its times are in order (it began at
// since, its process was last there at seen, not before since and not after started) and started is no later than
// NeedsYouAlertPeriodGap after seen. A time out of order is evidence of nothing, so it begins a new period.
func NeedsYouAlertPeriodContinues(keptMode, mode string, since, seen, started time.Time) bool {
	return mode != NeedsYouAlertModeOff && keptMode == mode && !since.IsZero() &&
		!seen.Before(since) && !seen.After(started) && started.Sub(seen) <= NeedsYouAlertPeriodGap
}

// NeedsYouAlertPeriodStore is the assistant's settings, where the period is kept.
type NeedsYouAlertPeriodStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// NeedsYouAlertPeriod is the alert's period as one process holds it: settled the first time it is asked for, then
// answered from memory. The zero value is ready, and not settled: that is not the same as settled with the alert
// off, whose mode is the empty one too.
type NeedsYouAlertPeriod struct {
	mu       sync.Mutex
	settled  bool
	mode     string
	since    time.Time
	endOwing bool // with the alert off: the store was not told, as far as this process knows, that the period ended
}

// NeedsYouAlertPeriodWait is the longest settling the period waits for the store, reading and writing together:
// the assistant's start waits for it. The read may take three fifths of it, so a store that does not answer the
// read still leaves the write its time. NeedsYouAlertPeriodStopWait is the longest a stopping process waits.
const (
	NeedsYouAlertPeriodWait     = 5 * time.Second
	NeedsYouAlertPeriodStopWait = 2 * time.Second
)

// Since is when the alert's period began, for a process that started at started and runs the alert in mode. The
// first call settles it: the period st keeps when this process goes on with it (NeedsYouAlertPeriodContinues),
// else a new one that begins with the process, and st is told which. Without a store, or when it cannot be read,
// the period begins with the process. With the alert off there is no period: the one st keeps is ended, and the
// answer is the zero time. A mode that changes while the process runs is settled again, and its period begins at
// now.
//
// With the alert off, a period that could not be read is ended too, in the time the read left. When that write
// fails as well, the process owes the store the end and Stops writes it; a process that goes away without
// stopping, or whose store takes no write until it has stopped, leaves the period as it was, and the alert turned
// on again within NeedsYouAlertPeriodGap goes on with it. A write that reported a failure may still have been
// kept: writing the end again changes nothing. An assistant that never ran the alert has nothing kept and writes
// nothing, then or as it stops.
func (p *NeedsYouAlertPeriod) Since(ctx context.Context, st NeedsYouAlertPeriodStore, mode string, started, now time.Time, logf func(string, ...any)) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.settled && p.mode == mode {
		return p.since
	}
	changed := p.settled
	p.settled, p.mode, p.since, p.endOwing = true, mode, started.UTC(), false
	if changed {
		p.since = now.UTC()
	}
	if mode == NeedsYouAlertModeOff {
		p.since = time.Time{}
	}
	if st == nil {
		return p.since
	}
	ctx, cancel := context.WithTimeout(ctx, NeedsYouAlertPeriodWait)
	defer cancel()
	var kept needsYouAlertPeriod
	found, err := readNeedsYouAlertPeriod(ctx, st, &kept)
	if err != nil {
		logf("inbox: needs-you alert: reading the period: %v", err)
	}
	if mode == NeedsYouAlertModeOff {
		if err != nil || found && kept != (needsYouAlertPeriod{}) {
			p.endOwing = !p.put(ctx, st, needsYouAlertPeriod{}, logf)
		}
		return p.since
	}
	if !changed && err == nil && found && NeedsYouAlertPeriodContinues(kept.Mode, mode, kept.Since, kept.Seen, started) {
		p.since = kept.Since.UTC()
	}
	p.put(ctx, st, needsYouAlertPeriod{Mode: mode, Since: p.since, Seen: now.UTC()}, logf)
	return p.since
}

// readNeedsYouAlertPeriod reads the period st keeps in the first three fifths of the time ctx has left.
func readNeedsYouAlertPeriod(ctx context.Context, st NeedsYouAlertPeriodStore, kept *needsYouAlertPeriod) (bool, error) {
	if by, ok := ctx.Deadline(); ok {
		read, cancel := context.WithDeadline(ctx, by.Add(-time.Until(by)*2/5))
		defer cancel()
		ctx = read
	}
	return st.Setting(ctx, NeedsYouAlertPeriodKey, kept)
}

// Stops tells the store, as the process stops, what the next one reads to see whether it goes on with the period:
// that the process was there at now, or, with the alert off, that the period ended when settling could not tell
// it so (Since). Nothing is written by a process that was never asked for the period, nor by one with the alert
// off that ended the period as it started or found none.
func (p *NeedsYouAlertPeriod) Stops(ctx context.Context, st NeedsYouAlertPeriodStore, now time.Time, logf func(string, ...any)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.settled || st == nil || p.mode == NeedsYouAlertModeOff && !p.endOwing {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), NeedsYouAlertPeriodStopWait)
	defer cancel()
	if p.mode == NeedsYouAlertModeOff {
		p.endOwing = !p.put(ctx, st, needsYouAlertPeriod{}, logf)
		return
	}
	p.put(ctx, st, needsYouAlertPeriod{Mode: p.mode, Since: p.since, Seen: now.UTC()}, logf)
}

// put tells st the period, and says whether st took it.
func (p *NeedsYouAlertPeriod) put(ctx context.Context, st NeedsYouAlertPeriodStore, period needsYouAlertPeriod, logf func(string, ...any)) bool {
	err := st.PutSetting(ctx, NeedsYouAlertPeriodKey, period)
	if err != nil {
		logf("inbox: needs-you alert: keeping the period: %v", err)
	}
	return err == nil
}
