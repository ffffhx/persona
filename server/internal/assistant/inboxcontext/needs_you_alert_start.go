package inboxcontext

import (
	"context"
	"time"
)

// How a process starts the needs-you alert. The settings are the environment's, read through the env the process
// hands in: this package reads no environment and no clock of its own.

// Settle settles the alert's period as the process starts (Since), with the mode env names (NeedsYouAlertEnv): a
// process that starts with the alert off ends the period it finds, whatever comes into the inbox while it runs.
func (p *NeedsYouAlertPeriod) Settle(ctx context.Context, st NeedsYouAlertPeriodStore, env func(string) string, started, now time.Time, logf func(string, ...any)) {
	p.Since(ctx, st, ParseNeedsYouAlertMode(env(NeedsYouAlertEnv)), started, now, logf)
}

// StartNeedsYouAlerts starts a needs-you alert pass of the inbox on its own goroutine, as env configures it: the mode
// (NeedsYouAlertEnv, and NeedsYouAlertPassMode for answersOnly), the quiet list (NeedsYouAlertQuietEnv) and the
// by-message rule (NeedsYouAlertByMessageEnv). It never holds its caller up. Nothing starts, and host is not asked
// for, while the mode is off or what the inbox keeps stored is not read yet (loaded). since is when the alert's
// period began for the pass's mode (NeedsYouAlertPeriod.Since); host is the inbox the pass reads and writes.
func StartNeedsYouAlerts[T comparable](env func(string) string, answersOnly, loaded bool, since func(mode string) time.Time, host func() NeedsYouAlertHost[T]) {
	mode := NeedsYouAlertPassMode(env(NeedsYouAlertEnv), answersOnly)
	if mode == NeedsYouAlertModeOff || !loaded {
		return
	}
	quiet := ParseNeedsYouAlertQuietList(env(NeedsYouAlertQuietEnv))
	h := host().ByMessage(ParseNeedsYouAlertMode(env(NeedsYouAlertByMessageEnv)))
	go RunNeedsYouAlerts(mode, quiet, func() time.Time { return since(mode) }, h)
}
