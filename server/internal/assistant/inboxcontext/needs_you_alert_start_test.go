package inboxcontext

import (
	"context"
	"testing"
	"time"
)

// A process hands its environment in; this package reads none. With no mode named, with a mode named while what the
// inbox keeps stored is not read yet, and for an outbox pass while the alert is off, nothing starts: neither the
// period nor the inbox is asked for.
func TestStartNeedsYouAlertsStartsNothingWhileOffOrNotLoaded(t *testing.T) {
	env := func(set map[string]string) func(string) string { return func(name string) string { return set[name] } }
	since := func(string) time.Time {
		t.Error("the period was asked for")
		return time.Time{}
	}
	host := func() NeedsYouAlertHost[string] {
		t.Error("the inbox was asked for")
		return NeedsYouAlertHost[string]{}
	}
	record := env(map[string]string{NeedsYouAlertEnv: NeedsYouAlertModeRecord, NeedsYouAlertByMessageEnv: NeedsYouAlertModeRecord})
	StartNeedsYouAlerts(env(nil), false, true, since, host)
	StartNeedsYouAlerts(env(nil), true, true, since, host) // an outbox batch, the alert off
	StartNeedsYouAlerts(env(map[string]string{NeedsYouAlertByMessageEnv: NeedsYouAlertModeOn}), false, true, since, host)
	StartNeedsYouAlerts(record, false, false, since, host)
	StartNeedsYouAlerts(record, true, false, since, host)
}

// Settle settles the period with the mode the environment names, as Since does with that mode: a process that starts
// with the alert on begins a period the store is told of, and one that starts with it off ends the period it finds.
func TestNeedsYouAlertPeriodSettleReadsTheModeOfTheEnvironment(t *testing.T) {
	ctx, st := context.Background(), newPeriodStore()
	logf := func(string, ...any) {}
	started := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	on := func(name string) string {
		if name == NeedsYouAlertEnv {
			return NeedsYouAlertModeOn
		}
		return ""
	}
	var first NeedsYouAlertPeriod
	first.Settle(ctx, st, on, started, started.Add(time.Second), logf)
	if got := first.Since(ctx, st, NeedsYouAlertModeOn, started, started.Add(time.Minute), logf); !got.Equal(started) {
		t.Fatalf("the period settled with the alert on began at %v, want the process's start %v", got, started)
	}
	var kept needsYouAlertPeriod
	if found, err := readNeedsYouAlertPeriod(ctx, st, &kept); err != nil || !found || kept.Mode != NeedsYouAlertModeOn || !kept.Since.Equal(started) {
		t.Fatalf("the store keeps %+v (found %v, err %v), want the period that began with the process", kept, found, err)
	}

	var next NeedsYouAlertPeriod
	next.Settle(ctx, st, func(string) string { return "" }, started.Add(time.Hour), started.Add(time.Hour), logf)
	var after needsYouAlertPeriod // read into a value of its own: a period that ended may be stored with no field at all
	if found, err := readNeedsYouAlertPeriod(ctx, st, &after); err != nil || found && after != (needsYouAlertPeriod{}) {
		t.Fatalf("a process that started with the alert off left %+v (found %v, err %v), want the period ended", after, found, err)
	}
}
