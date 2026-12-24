package cardreport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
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
// one line a label may quote. Receipt is the hub's receipt for the hand-in the message answers, "" for a report known
// only by its block.
type FinalReport struct {
	Machine, Session, ItemID, Line, Receipt string
	At                                      time.Time
}

// An Agent hands in a full report by saying so in its done report (report_to_supervisor with full_report). It says
// that its reply is the report; it never says which message that is. The hub does: it answers the call with a receipt
// for the task (WithReceipt), the runtime writes the call and the answer into the session's transcript, and the
// report is the Agent's last message after that answer in the same turn, once the runtime has ended the turn.
const (
	reportTool  = "report_to_supervisor"
	receiptLead = "Full report receipt: "
	receiptLen  = 12 // hex digits
	turnEndKind = "turn_duration"
)

// Receipt is the hub's mark for one full-report hand-in it accepted for task todoID from an Agent's session: the same
// when a report is delivered again (its report id), else one for each report time.
func Receipt(todoID, machine, session, reportID string, at time.Time) string {
	if reportID == "" {
		reportID = at.UTC().Format(time.RFC3339Nano)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{todoID, machine, session, reportID}, "\x00")))
	return hex.EncodeToString(sum[:receiptLen/2])
}

// WithReceipt puts receipt, for task todoID, on the first line of the hub's answer to the report, where a page that
// clips a long answer still shows it.
func WithReceipt(answer, todoID, receipt string) string {
	return receiptLead + todoID + " " + receipt + "\n" + answer
}

// receiptIn is the receipt for task todoID in the hub's answer to a report, "" when the answer has none of the hub's
// shape (Receipt).
func receiptIn(answer, todoID string) string {
	for line := range strings.Lines(answer) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), receiptLead+todoID+" ")
		if ok && len(rest) == receiptLen && strings.Trim(rest, "0123456789abcdef") == "" {
			return rest
		}
	}
	return ""
}

// reportCall is a report to the supervisor the hub has not answered yet in the turn being read: when the Agent made
// it, and whether it hands in a full report.
type reportCall struct {
	at       time.Time
	declared bool
}

// reportCallOf reads it as an Agent's report made through Persona's own tool, called directly or folded. A tool of
// another server is none, whatever its name ends with.
func reportCallOf(it proto.Item) (reportCall, bool) {
	if it.Role != "assistant" || it.Kind != proto.KindToolUse || it.ToolUseID == "" {
		return reportCall{}, false
	}
	name, raw := transcript.PersonaToolCall(it)
	if name != reportTool {
		return reportCall{}, false
	}
	var input struct {
		Kind       string `json:"kind"`
		FullReport bool   `json:"full_report"`
	}
	return reportCall{at: it.TS, declared: json.Unmarshal(raw, &input) == nil && input.Kind == "done" && input.FullReport}, true
}

// held reports whether the task held b's session at the moment at; a moment with no time is not one it held.
func (b Binding) held(at time.Time) bool {
	return !at.IsZero() && !at.Before(b.LinkedAt) && (b.ReleasedAt.IsZero() || !at.After(b.ReleasedAt))
}

// heldInOrder reports whether the task held b's session at each of the moments, given in the order their items were
// written: none without a time, and none earlier than the one before it.
func (b Binding) heldInOrder(moments ...time.Time) bool {
	for i, at := range moments {
		if !b.held(at) || i > 0 && at.Before(moments[i-1]) {
			return false
		}
	}
	return true
}

// handIns reads the full reports handed in for task todoID from a page of b's session, oldest item first. replies
// names each report message by its place in items, with the receipt it answers. A hand-in names a message only when
// all of it is one turn of the task's hold on the session: the Agent's call, the hub's receipt for it, the Agent's
// last message after that receipt, and the end the runtime wrote (a turn_duration item), with nothing that ends or
// begins a turn in between. Each of the four has a time, in that order, inside the hold (heldInOrder).
//
// unplaced holds the times of every hand-in that names no message: a call the hub gave no receipt for (it failed, or
// the hub is older than the field), a call still waiting for its answer when its turn ended or another prompt, wake
// or notice began one (an answer that arrives after that belongs to no turn and is not read), a receipt with no
// message after it, a call, receipt, message or turn end from outside the hold or with no time, and a turn that was
// stopped, is still going, or has no end the runtime wrote. The message such a hand-in would have named counts with
// its own time, so an older report is never taken for the task's latest in its place.
func (b Binding) handIns(todoID string, items []proto.Item) (replies map[int]string, unplaced []time.Time) {
	replies = map[int]string{}
	calls := map[string]reportCall{} // the turn's reports the hub has not answered, by their tool use
	var (
		receipt string    // the newest receipt in the turn being read
		called  time.Time // when the Agent made the call it answers
		since   time.Time // when the hub gave it
		reply   = -1      // the Agent's last message after it
	)
	leave := func() { // the turn is over, or not known to be: what it handed in names no message
		for _, c := range calls {
			if c.declared {
				unplaced = append(unplaced, c.at)
			}
		}
		clear(calls)
		if receipt != "" {
			unplaced = append(unplaced, since)
			if reply >= 0 {
				unplaced = append(unplaced, items[reply].TS)
			}
		}
		receipt, reply = "", -1
	}
	for i, it := range items {
		switch {
		case it.Kind == proto.KindToolUse:
			if c, ok := reportCallOf(it); ok {
				calls[it.ToolUseID] = c
			}
		case it.Kind == proto.KindToolResult:
			c, waiting := calls[it.ToolUseID]
			if !waiting {
				continue // another tool's answer, or one that came after its turn was over
			}
			delete(calls, it.ToolUseID)
			r := ""
			if !it.IsError && it.Role == "user" {
				r = receiptIn(it.Text, todoID)
			}
			switch {
			case r != "" && c.declared && b.held(c.at) && b.held(it.TS):
				if receipt != "" {
					unplaced = append(unplaced, since) // an earlier receipt of the turn has no message of its own
				}
				receipt, called, since, reply = r, c.at, it.TS, -1
			case r != "" || c.declared:
				unplaced = append(unplaced, c.at, it.TS)
			}
		case it.Kind == proto.KindText && it.Role == "assistant":
			if receipt != "" && strings.TrimSpace(it.Text) != "" {
				reply = i
			}
		case it.Kind == turnEndKind:
			if receipt != "" && reply >= 0 && b.heldInOrder(called, since, items[reply].TS, it.TS) {
				replies[reply], receipt, reply = receipt, "", -1
			}
			leave() // an end with no time, or one written after the task let the session go, ends no hand-in
		case it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice,
			it.Wake || it.Injected != nil || it.Task != nil || it.Role == "user" && it.ToolUseID == "":
			leave() // the turn was stopped, or another one began
		}
	}
	leave()
	return replies, unplaced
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

// LatestFinalReport is the newest report among the messages the sessions of task todoID wrote while the task held
// them, or false when that message cannot be named for certain. Two things name a message as a report, and nothing
// else does: the hub's receipt for a full report the Agent handed in (handIns), and a complete work report block at
// the message's end (textfmt.FinalWorkReport). It never guesses from a reply's length or position: a closing remark
// after the report, later turns that only confirm, and a later session that only hands the result over are not
// reports and are passed over, so the last report named stays the task's until a newer one is.
//
// A report_to_supervisor call alone names no message. A transcript written before the hub gave receipts, or by an
// Agent that did not say its reply is the full report, holds turns that look the same whether they end with the
// report or with a short confirmation, and neither is linked (the card keeps what the supervisor attached). Such
// history cannot be given receipts afterwards.
//
// expect is the receipt of the hand-in the hub holds as the task's latest report, "" when its latest report is none
// or the hub no longer remembers: the answer must then be that hand-in's message, so a report the hub accepted before
// its turn reached the transcript is never passed over for an older one.
//
// read answers the newest ReportReadTurns turns of one session (false when the node cannot be asked), for at most
// ReportMaxReads sessions, newest link first, all within ReportReadBudget. Anything that may hold a newer report but
// could not be checked withholds the answer: a session not read (the budget ran out, too), older turns a page left
// out, a message clipped for the page, a report heading that does not parse, a hand-in that names no message, a
// message with no timestamp to place it in the task's hold on the session, and a session the hub counts as another
// task's.
func LatestFinalReport(ctx context.Context, todoID, expect string, bindings []Binding, read func(context.Context, Binding) (Page, bool)) (FinalReport, bool) {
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
		if r, ok := b.newestReport(todoID, page, &doubt); ok && (!found || r.At.After(best.At)) {
			best, found = r, true
		}
	}
	if !found || doubt.open || !doubt.at.Before(best.At) || expect != "" && best.Receipt != expect {
		return FinalReport{}, false
	}
	return best, true
}

// newestReport is the newest report among the messages of page that b owns: an Agent's text written from LinkedAt to
// ReleasedAt that is the message of a full report handed in for task todoID, or ends with a complete work report
// block. A message that may be a report but cannot be verified, a hand-in that names no message, and the older turns
// the page left out are recorded in doubt with the latest time each can have.
func (b Binding) newestReport(todoID string, page Page, doubt *reportDoubt) (FinalReport, bool) {
	replies, unplaced := b.handIns(todoID, page.Items)
	for _, at := range unplaced {
		if at.IsZero() || b.held(at) {
			doubt.until(at)
		}
	}
	whole, oldest := !page.HasMore, time.Time{}
	for i := len(page.Items) - 1; i >= 0; i-- {
		it := page.Items[i]
		receipt, handedIn := replies[i]
		text := it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != ""
		if it.TS.IsZero() {
			if text && (it.FullSize > 0 || handedIn || hasReportHeading(it.Text)) {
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
		found := FinalReport{Machine: b.Machine, Session: b.Session, ItemID: it.ID, Receipt: receipt, At: it.TS}
		switch report, ok := textfmt.FinalWorkReport(it.Text); {
		case it.FullSize > 0, (ok || handedIn) && it.ID == "":
			doubt.until(it.TS)
		case ok:
			found.Line = reportLine(it.Text, report)
			return found, true
		case handedIn:
			found.Line = ReplyFirstLine(it.Text)
			return found, true
		case hasReportHeading(it.Text):
			doubt.until(it.TS)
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
