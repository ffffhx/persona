package cardreport

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Hub is what the search for a report asks of the assistant's platform, which answers both (platform.Base): the web
// app's public address, "" when none is set, and a device.call to one of the user's machines, its answer read into
// out.
type Hub interface {
	WebBase(ctx context.Context) string
	Call(ctx context.Context, device, method string, params, out any) error
}

// Acceptance is an accepted review whose result the owner reads, as the search for the Agent's report needs it: the
// task, the supervisor's own links (the legacy one beside them), the sessions the task records as its own (not the
// ones an Agent spawned, a reviewer's, nor dismissed ones), the receipt the hub expects (LatestFinalReport) and the
// language of the link's label. Holder names the open task that holds a session now, "" when none does; nil asks
// nobody.
type Acceptance struct {
	TodoID   string
	Legacy   string
	Links    []Link
	Bindings []Binding
	Expect   string
	Lang     i18n.Lang
	Holder   func(ctx context.Context, machine, session string) string
}

// WithAgentReport adds, to an accepted review's card links, the way to the task's latest final work report: that
// message in its Agent's conversation (deeplink.At), labelled with one line of it; the card never carries its text.
// LatestFinalReport names the message from the newest turns of the task's sessions, read from their machines, and
// names none when it cannot be sure. The links come back as they were then, when the hub has no web address, and,
// before any session is read or any holder asked, when the supervisor's links hold a report or fill the card.
func WithAgentReport(ctx context.Context, hub Hub, a Acceptance) []Link {
	web := hub.WebBase(ctx)
	if web == "" || LinksReport(a.TodoID, a.Legacy, a.Links) || CardFull(a.Legacy, a.Links) {
		return a.Links
	}
	bound := slices.Clone(a.Bindings)
	for i := range bound {
		b := &bound[i]
		if !b.ReleasedAt.IsZero() || a.Holder == nil {
			continue
		}
		if holder := a.Holder(ctx, b.Machine, b.Session); holder != "" && holder != a.TodoID {
			b.Disputed = true // the task never let the session go, yet the hub counts it as another open task's
		}
	}
	report, ok := LatestFinalReport(ctx, a.TodoID, a.Expect, bound, func(ctx context.Context, b Binding) (page Page, ok bool) {
		params := map[string]any{"session_id": b.Session, "turns": ReportReadTurns, "lazy_images": true}
		ok = hub.Call(ctx, b.Machine, assistantwire.DeviceSessionItems, params, &page) == nil
		return page, ok
	})
	if !ok {
		return a.Links
	}
	label := i18n.T(a.Lang, "assistant-reports.accept_agent_report", i18n.Args{"line": report.Line})
	at := deeplink.At(deeplink.Web(web, deeplink.Session(report.Machine, report.Session)), report.ItemID)
	return WithReportLink(a.Legacy, a.Links, label, at)
}

// handInKey carries, in the context of a report the hub is taking, the receipt of the full report it hands in.
type handInKey struct{}

// HandIn starts a full report's hand-in: an Agent's done report for task todoID that says the reply ending its turn
// is its complete report. The context it returns carries the hub's receipt for it (HandedIn), which the report's
// progress keeps as the task's latest; receipted, deferred by the caller, puts the receipt on the answer of a report
// the hub took, so the runtime writes it into the transcript beside the call and the acceptance card finds the reply
// by it. A report the hub refused gets none.
func HandIn(ctx context.Context, todoID, machine, session, reportID string, at time.Time) (handed context.Context, receipted func(answer *string, err *error)) {
	receipt := Receipt(todoID, machine, session, reportID, at)
	return context.WithValue(ctx, handInKey{}, receipt), func(answer *string, err *error) {
		if *err == nil {
			*answer = WithReceipt(*answer, todoID, receipt)
		}
	}
}

// HandedIn is the receipt of the full report the report in ctx hands in, "" when it hands in none.
func HandedIn(ctx context.Context) string {
	receipt, _ := ctx.Value(handInKey{}).(string)
	return receipt
}
