package cardreport

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ReportReadTurns is how many of a session's newest turns one read asks for (the node's cap for a page of turns),
// ReportMaxReads how many of a task's sessions LatestFinalReport reads, and ReportReadBudget how long all of those
// reads may take together: an acceptance waits for the search, so a node that does not answer costs it this once, not
// once per session. The search is bounded, and what it leaves unread counts against its answer instead of being taken
// for empty.
const (
	ReportReadTurns  = 10
	ReportMaxReads   = 3
	ReportReadBudget = 10 * time.Second
)

// Binding is one Agent session as a task records it: when the task linked it and, once it has, when it let it go
// (zero while the task holds it). Disputed says the hub now counts the session as another open task's.
type Binding struct {
	Machine, Session     string
	LinkedAt, ReleasedAt time.Time
	Disputed             bool
}

// Page is the newest part of a session's transcript as session.items answers it, oldest item first, and whether older
// items were left out.
type Page struct {
	Items   []proto.Item `json:"items"`
	HasMore bool         `json:"has_more"`
}

// FinalReport places a task's latest final work report: the message, its conversation, when it was written and the
// one line a label may quote.
type FinalReport struct {
	Machine, Session, ItemID, Line string
	At                             time.Time
}

// reportDoubt is the latest moment at which a message the search could not read or verify may have been written; open
// when nothing bounds that moment.
type reportDoubt struct {
	at   time.Time
	open bool
}

// until records that such a message may be as new as at; a zero at is no bound at all.
func (d *reportDoubt) until(at time.Time) {
	if at.IsZero() {
		d.open = true
	} else if at.After(d.at) {
		d.at = at
	}
}

// LatestFinalReport is the newest complete work report (textfmt.FinalWorkReport) among the messages a task's sessions
// wrote while the task held them, or false when that message cannot be named for certain. It never guesses from a
// reply's length or position: a closing remark after the report, later turns that only confirm, and a later session
// that only hands the result over are not reports and are passed over.
//
// The report's own heading and fields are the only thing that names a message as the report. A report_to_supervisor
// call says that the turn handed the work in, not which of the Agent's messages holds the report: an Agent that
// reports done and then writes its report as ordinary text, and in a later turn reports done again and answers with a
// short confirmation, leaves two turns that look the same to the hub. Neither message is linked then (the card keeps
// what the supervisor attached), since choosing one by its length, its wording or its place would be a guess.
//
// read answers the newest ReportReadTurns turns of one session (false when the node cannot be asked), for at most
// ReportMaxReads sessions, newest link first, all within ReportReadBudget. Anything that may hold a newer report but
// could not be checked withholds the answer: a session not read (the budget ran out, too), older turns a page left
// out, a message clipped for the page, a report heading that does not parse, a message with no timestamp to place it
// in the task's hold on the session, and a session the hub counts as another task's.
func LatestFinalReport(ctx context.Context, bindings []Binding, read func(context.Context, Binding) (Page, bool)) (FinalReport, bool) {
	ctx, cancel := context.WithTimeout(ctx, ReportReadBudget)
	defer cancel()
	bound := slices.Clone(bindings)
	slices.SortStableFunc(bound, func(a, b Binding) int { return b.LinkedAt.Compare(a.LinkedAt) })
	var (
		best  FinalReport
		found bool
		doubt reportDoubt
		reads int
	)
	for _, b := range bound {
		switch {
		case found && !b.ReleasedAt.IsZero() && b.ReleasedAt.Before(best.At):
			continue // the task let it go before the newest report found: nothing it owns there is newer
		case b.LinkedAt.IsZero() || b.Disputed || reads >= ReportMaxReads || ctx.Err() != nil:
			doubt.until(b.ReleasedAt)
			continue
		}
		reads++
		page, ok := read(ctx, b)
		if !ok {
			doubt.until(b.ReleasedAt)
			continue
		}
		if r, ok := b.newestReport(page, &doubt); ok && (!found || r.At.After(best.At)) {
			best, found = r, true
		}
	}
	if !found || doubt.open || !doubt.at.Before(best.At) {
		return FinalReport{}, false
	}
	return best, true
}

// newestReport is the newest complete work report among the messages of page that b owns: an Agent's text written
// from LinkedAt to ReleasedAt. A message that may be a report but cannot be verified, and the older turns the page
// left out, are recorded in doubt with the latest time each can have.
func (b Binding) newestReport(page Page, doubt *reportDoubt) (FinalReport, bool) {
	whole, oldest := !page.HasMore, time.Time{}
	for i := len(page.Items) - 1; i >= 0; i-- {
		it := page.Items[i]
		text := it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != ""
		if it.TS.IsZero() {
			if text && (it.FullSize > 0 || hasReportHeading(it.Text)) {
				doubt.open = true // nothing says whether the task held the session when this was written
			}
			continue
		}
		oldest = it.TS
		if it.TS.Before(b.LinkedAt) {
			whole = true // the page goes back past the moment the task took the session
			continue
		}
		if !text || !b.ReleasedAt.IsZero() && it.TS.After(b.ReleasedAt) {
			continue
		}
		switch report, ok := textfmt.FinalWorkReport(it.Text); {
		case it.FullSize > 0, ok && it.ID == "", !ok && hasReportHeading(it.Text):
			doubt.until(it.TS)
		case ok:
			return FinalReport{Machine: b.Machine, Session: b.Session, ItemID: it.ID, Line: reportLine(it.Text, report), At: it.TS}, true
		}
	}
	if !whole {
		if !b.ReleasedAt.IsZero() && (oldest.IsZero() || b.ReleasedAt.Before(oldest)) {
			oldest = b.ReleasedAt
		}
		doubt.until(oldest)
	}
	return FinalReport{}, false
}

// hasReportHeading reports whether text carries a work report's heading, a complete report or not.
func hasReportHeading(text string) bool {
	return strings.Contains(text, textfmt.WorkReportEnglish) || strings.Contains(text, textfmt.WorkReportChinese) ||
		strings.Contains(text, textfmt.WorkReportJapanese)
}

// reportLine is the one line a label quotes for a report: the first line of what the Agent wrote before it, else what
// its Did field says, else its heading.
func reportLine(text string, report textfmt.WorkReport) string {
	if line := ReplyFirstLine(text[:report.Start]); line != "" {
		return line
	}
	for field := range strings.Lines(report.Body) {
		if did, ok := strings.CutPrefix(field, "- Did: "); ok {
			return strings.TrimSpace(did)
		}
	}
	return ReplyFirstLine(text[report.Start:])
}

// ReplyFirstLine is the first line of an Agent's reply as a card label quotes it: its Markdown heading, quote and
// list marks dropped. "" for a blank reply.
func ReplyFirstLine(reply string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(reply), "\n")
	first = strings.TrimSpace(first)
	if stripped := strings.TrimSpace(strings.TrimLeft(first, "#>*- ")); stripped != "" {
		return stripped
	}
	return first
}

// LinksReport reports whether the supervisor's own links already open a report: one marked as a report, or a report
// page the hub keeps for task todoID (Materialize). That link stands for the result, and no automatic one joins it.
func LinksReport(todoID, legacy string, links []Link) bool {
	page := ReportPagePath(todoID, "")
	if strings.Contains(legacy, page) {
		return true
	}
	for _, lk := range links {
		if visualevidence.NormalizeLinkKind(lk.Kind) == proto.TodoCardLinkKindReport || strings.Contains(lk.URL, page) {
			return true
		}
	}
	return false
}

// WithReportLink adds the Agent's final work report to an accepted review's card links, as one more link labelled
// label (the card carries the way to the report, never its text). links comes back as it was when there is no report
// address, when the review already links it (in links or as its legacy link), or when the supervisor's own links, the
// legacy one counted once, already fill the card (MaxLinks): what the supervisor attached is never pushed off the card.
func WithReportLink(legacy string, links []Link, label, reportURL string) []Link {
	reportURL, legacy = strings.TrimSpace(reportURL), strings.TrimSpace(legacy)
	if reportURL == "" || legacy == reportURL || CardFull(legacy, links) {
		return links
	}
	for _, lk := range links {
		if strings.TrimSpace(lk.URL) == reportURL {
			return links
		}
	}
	return append(append([]Link(nil), links...), Link{Label: clipLabel(label), URL: reportURL, Kind: proto.TodoCardLinkKindReport})
}

// CardFull reports whether the supervisor's own links, the legacy one counted once, already fill the card (MaxLinks).
// No report link can join them, so a caller asks before it reads any session for one.
func CardFull(legacy string, links []Link) bool {
	legacy = strings.TrimSpace(legacy)
	count := len(links)
	if legacy != "" && !slices.ContainsFunc(links, func(lk Link) bool { return strings.TrimSpace(lk.URL) == legacy }) {
		count++
	}
	return count >= MaxLinks
}
