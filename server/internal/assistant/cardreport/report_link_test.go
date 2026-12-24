package cardreport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

var reportT0 = time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)

// at is a moment minutes after the task took its first session.
func at(minutes int) time.Time {
	return reportT0.Add(time.Duration(minutes) * time.Minute)
}

const workReport = textfmt.WorkReportEnglish + "\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Did: compared three vendors\n---"

// say is an Agent's message written so many minutes in; ask is the user's.
func say(id string, minutes int, text string) proto.Item {
	return proto.Item{ID: id, TS: at(minutes), Role: "assistant", Kind: proto.KindText, Text: text}
}

func ask(id string, minutes int, text string) proto.Item {
	return proto.Item{ID: id, TS: at(minutes), Role: "user", Kind: proto.KindText, Text: text}
}

func TestReplyFirstLine(t *testing.T) {
	for _, tc := range []struct{ reply, want string }{
		{"## Findings\n\n- one\n- two", "Findings"},
		{"\n\n  Three vendors support it.\nDetails follow.", "Three vendors support it."},
		{"> quoted start\nrest", "quoted start"},
		{"- first bullet", "first bullet"},
		{"---\nbody", "---"},
		{"   ", ""},
		{"", ""},
	} {
		if got := ReplyFirstLine(tc.reply); got != tc.want {
			t.Errorf("ReplyFirstLine(%q) = %q, want %q", tc.reply, got, tc.want)
		}
	}
}

// The link goes to the task's own latest complete work report, never to a closing remark, a later acknowledgement,
// another task's report or a message that cannot be checked; when it cannot be sure there is no link.
func TestLatestFinalReport(t *testing.T) {
	full := "Vendor B is the best fit.\n\n" + workReport
	own := Binding{Machine: "mac", Session: "s1", LinkedAt: at(0)}
	clipped := say("big", 8, "A very long reply\n…")
	clipped.FullSize = 90_000
	untimed := proto.Item{ID: "r0", Role: "assistant", Kind: proto.KindText, Text: full}
	unnamed := say("", 5, full)

	later := Binding{Machine: "mac", Session: "s2", LinkedAt: at(20)}
	let := Binding{Machine: "mac", Session: "s1", LinkedAt: at(0), ReleasedAt: at(10)}
	in := func(items ...proto.Item) map[string]Page {
		return map[string]Page{"s1": {Items: items}}
	}
	cut := func(items ...proto.Item) map[string]Page {
		return map[string]Page{"s1": {Items: items, HasMore: true}}
	}
	two := func(first, second Page) map[string]Page {
		return map[string]Page{"s1": first, "s2": second}
	}
	page := func(items ...proto.Item) Page {
		return Page{Items: items}
	}

	for _, tc := range []struct {
		name  string
		bound []Binding
		pages map[string]Page
		want  string // "<session>/<item>", "" for no link
	}{
		{"the report alone", []Binding{own}, in(ask("u1", 1, "Compare the vendors"), say("r1", 5, full)), "s1/r1"},
		{"a closing remark after the report in the same turn", []Binding{own}, in(ask("u1", 1, "Compare"), say("r1", 5, full), say("c1", 6, "Submitted.")), "s1/r1"},
		{"later turns that only confirm", []Binding{own}, in(say("r1", 5, full), ask("u2", 7, "Sent?"), say("c1", 8, "Yes, sent."), ask("u3", 9, "Sure?"), say("c2", 10, "Yes."), ask("u4", 11, "Thanks"), say("c3", 12, "Done.")), "s1/r1"},
		{"a report in the page although older turns were left out", []Binding{own}, cut(say("r1", 5, full), ask("u2", 7, "Sent?"), say("c1", 8, "Yes.")), "s1/r1"},
		{"only confirmations and older turns left out", []Binding{own}, cut(ask("u2", 7, "Sent?"), say("c1", 8, "Yes, sent.")), ""},
		{"no report at all", []Binding{own}, in(ask("u1", 1, "Compare"), say("c1", 8, "Here is what I found, in prose only.")), ""},
		{"an empty session", []Binding{own}, in(), ""},
		{"no session", nil, nil, ""},

		{"a later session that only hands the result over", []Binding{own, later}, two(page(say("r1", 5, full)), page(ask("u9", 21, "Hand it over"), say("c9", 22, "Submitted."))), "s1/r1"},
		{"a later session with unread older turns", []Binding{own, later}, two(page(say("r1", 5, full)), Page{Items: []proto.Item{say("c9", 30, "Submitted.")}, HasMore: true}), ""},
		{"the newer of two sessions' reports, whichever was linked first", []Binding{own, later}, two(page(say("r1", 40, full)), page(say("r2", 25, full))), "s1/r1"},
		{"a later session that could not be read", []Binding{own, later}, in(say("r1", 5, full)), ""},
		{"an unread session the task let go before the report", []Binding{{Machine: "mac", Session: "s0", LinkedAt: at(-60), ReleasedAt: at(-30)}, own}, in(say("r1", 5, full)), "s1/r1"},
		{"a session the hub counts as another task's", []Binding{own, {Machine: "mac", Session: "s2", LinkedAt: at(20), Disputed: true}}, two(page(say("r1", 5, full)), page(say("r2", 25, full))), ""},
		{"a binding with no link time", []Binding{{Machine: "mac", Session: "s1"}}, in(say("r1", 5, full)), ""},

		{"another task's report from before the session was linked", []Binding{own}, in(say("old", -30, full), ask("u1", 1, "Now this task"), say("c1", 4, "Working on it.")), ""},
		{"its own report after another task's", []Binding{own}, in(say("old", -30, full), ask("u1", 1, "Now this task"), say("r1", 5, full)), "s1/r1"},
		{"another task's report after the session was released", []Binding{let}, in(say("r1", 5, full), ask("u5", 15, "A different task"), say("later", 20, full)), "s1/r1"},
		{"only another task's turns after the release, older ones left out", []Binding{let}, cut(ask("u5", 15, "A different task"), say("later", 20, full)), ""},

		{"a clipped message after the report", []Binding{own}, in(say("r1", 5, full), clipped), ""},
		{"a clipped message before the report", []Binding{own}, in(clipped, say("r1", 9, full)), "s1/r1"},
		{"a report with no timestamp", []Binding{own}, in(untimed), ""},
		{"a report with no message id", []Binding{own}, in(unnamed), ""},
		{"a report followed by more text in the same message", []Binding{own}, in(say("r1", 5, full), say("m1", 9, full+"\n\nSubmitted.")), ""},
		{"a report heading quoted in a code fence after the report", []Binding{own}, in(say("r1", 5, full), say("m1", 9, "The format is:\n\n```\n"+workReport+"\n```")), ""},
		{"the report block alone, in Chinese", []Binding{own}, in(say("r1", 5, strings.Replace(workReport, textfmt.WorkReportEnglish, textfmt.WorkReportChinese, 1)), say("c1", 6, "已交")), "s1/r1"},
		{"a user message that pastes a report", []Binding{own}, in(ask("u1", 1, full), say("c1", 4, "Noted.")), ""},
	} {
		got, ok := LatestFinalReport(context.Background(), "todo_1", "", tc.bound, func(_ context.Context, b Binding) (Page, bool) {
			p, ok := tc.pages[b.Session]
			return p, ok
		})
		where := ""
		if ok {
			where = got.Session + "/" + got.ItemID
		}
		if where != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: report %q (ok %v), want %q", tc.name, where, ok, tc.want)
		}
		if ok && (got.Machine != "mac" || got.At.IsZero() || got.Line == "") {
			t.Errorf("%s: incomplete report %+v", tc.name, got)
		}
	}
}

// The search is bounded: no more than ReportMaxReads sessions are read, and one left unread that may hold a newer
// report withholds the link.
func TestLatestFinalReportReadsABoundedNumberOfSessions(t *testing.T) {
	full := "Vendor B is the best fit.\n\n" + workReport
	var bound []Binding
	for i, name := range []string{"s1", "s2", "s3", "s4"} {
		bound = append(bound, Binding{Machine: "mac", Session: name, LinkedAt: at(i * 10)})
	}
	var asked []string
	read := func(_ context.Context, b Binding) (Page, bool) {
		asked = append(asked, b.Session)
		return Page{Items: []proto.Item{say("r-"+b.Session, 100, full)}}, true
	}
	if got, ok := LatestFinalReport(context.Background(), "todo_1", "", bound, read); ok {
		t.Errorf("report %+v with a held session unread, want none", got)
	}
	if strings.Join(asked, ",") != "s4,s3,s2" {
		t.Errorf("read %v, want the three newest links, newest first", asked)
	}
	// The same, with the oldest session let go before the report was written: it cannot hold a newer one.
	asked, bound[0].ReleasedAt = nil, at(5)
	if got, ok := LatestFinalReport(context.Background(), "todo_1", "", bound, read); !ok || got.Session != "s4" || len(asked) != ReportMaxReads {
		t.Errorf("report %+v (ok %v) after reading %v, want the newest session's", got, ok, asked)
	}
}

// All the reads of one search share one deadline (ReportReadBudget): once it is spent no further session is asked, and
// the sessions left unread withhold the link like any other unread one. An acceptance therefore waits for a node that
// does not answer once, not once per session.
func TestLatestFinalReportStopsReadingWhenItsTimeIsSpent(t *testing.T) {
	full := "Vendor B is the best fit.\n\n" + workReport
	bound := []Binding{{Machine: "mac", Session: "s1", LinkedAt: at(0)}, {Machine: "mac", Session: "s2", LinkedAt: at(10)}}
	ctx, spend := context.WithCancel(context.Background())
	defer spend()
	var asked []string
	read := func(ctx context.Context, b Binding) (Page, bool) {
		asked = append(asked, b.Session)
		if _, bounded := ctx.Deadline(); !bounded {
			t.Errorf("the read of %s has no deadline", b.Session)
		}
		spend() // the node took all the time there was
		return Page{Items: []proto.Item{say("r-"+b.Session, 100, full)}}, true
	}
	if got, ok := LatestFinalReport(ctx, "todo_1", "", bound, read); ok || strings.Join(asked, ",") != "s2" {
		t.Errorf("report %+v (ok %v) after reading %v, want none after the one read the time allowed", got, ok, asked)
	}
	asked = nil
	if got, ok := LatestFinalReport(ctx, "todo_1", "", bound, read); ok || len(asked) != 0 {
		t.Errorf("report %+v (ok %v) after reading %v, want no read with no time left", got, ok, asked)
	}
}

// The label quotes what the Agent wrote before the report, else what the report says it did, else its heading.
func TestFinalReportLine(t *testing.T) {
	bare := textfmt.WorkReportEnglish + "\n- Status: blocked\n- Merged: no\n- Deployed: no\n---"
	for _, tc := range []struct{ text, want string }{
		{"## Vendor comparison\n\nDetails.\n\n" + workReport, "Vendor comparison"},
		{workReport, "compared three vendors"},
		{bare, "Persona work report"},
	} {
		got, ok := LatestFinalReport(context.Background(), "todo_1", "", []Binding{{Machine: "mac", Session: "s1", LinkedAt: at(0)}}, func(context.Context, Binding) (Page, bool) {
			return Page{Items: []proto.Item{say("r1", 5, tc.text)}}, true
		})
		if !ok || got.Line != tc.want {
			t.Errorf("line %q (ok %v) for %q, want %q", got.Line, ok, tc.text, tc.want)
		}
	}
}

func TestLinksReport(t *testing.T) {
	page := "https://hub.example.com" + ReportPagePath("todo_1", "rpt_abc")
	for _, tc := range []struct {
		name   string
		legacy string
		links  []Link
		want   bool
	}{
		{"nothing attached", "", nil, false},
		{"a pull request and a preview", "https://example.com/pr/1", []Link{{Label: "Preview", URL: "https://example.com/p", Kind: proto.TodoCardLinkKindPreview}}, false},
		{"a link marked as a report", "", []Link{{Label: "Report", URL: "https://example.com/doc", Kind: proto.TodoCardLinkKindReport}}, true},
		{"the task's stored report page among the links", "", []Link{{Label: "Report", URL: page}}, true},
		{"the task's stored report page as the legacy link", page, nil, true},
		{"another task's stored report page", "", []Link{{Label: "Report", URL: "https://hub.example.com" + ReportPagePath("todo_2", "rpt_abc")}}, false},
	} {
		if got := LinksReport("todo_1", tc.legacy, tc.links); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWithReportLink(t *testing.T) {
	const report = "https://hub.example.com/s/mac/sess?at=item-9"
	link := func(n string) Link { return Link{Label: "L" + n, URL: "https://example.com/" + n} }

	// The supervisor attached nothing: the report is the card's link, labelled and marked as a report.
	got := WithReportLink("", nil, "Agent's full report: Findings", report)
	if len(got) != 1 || got[0] != (Link{Label: "Agent's full report: Findings", URL: report, Kind: proto.TodoCardLinkKindReport}) {
		t.Fatalf("with no links: %+v", got)
	}

	// It is added after the supervisor's links, which stay as they were; the input is not written to.
	own := []Link{link("a"), link("b")}
	got = WithReportLink(own[0].URL, own, "report", report)
	if len(got) != 3 || got[0] != own[0] || got[1] != own[1] || got[2].URL != report || len(own) != 2 {
		t.Fatalf("after the supervisor's links: %+v (input %+v)", got, own)
	}

	// A long label is clipped to the card's label budget.
	got = WithReportLink("", nil, strings.Repeat("word ", 40), report)
	if n := len([]rune(got[0].Label)); n == 0 || n > LabelMaxRunes+1 {
		t.Fatalf("label of %d runes, want at most %d and the ellipsis", n, LabelMaxRunes)
	}

	for _, tc := range []struct {
		name   string
		legacy string
		links  []Link
		url    string
		want   int
	}{
		{"no report address", "", []Link{link("a")}, "", 1},
		{"already the legacy link", report, nil, report, 0},
		{"already among the links", "", []Link{link("a"), {Label: "Report", URL: report}}, report, 2},
		{"four links fill the card", "", []Link{link("a"), link("b"), link("c"), link("d")}, report, 4},
		{"three links and a separate legacy link fill the card", "https://example.com/pr", []Link{link("a"), link("b"), link("c")}, report, 3},
		{"three links whose first is the legacy link leave room", "https://example.com/a", []Link{link("a"), link("b"), link("c")}, report, 4},
		{"two links and a separate legacy link leave room", "https://example.com/pr", []Link{link("a"), link("b")}, report, 3},
	} {
		if got := WithReportLink(tc.legacy, tc.links, "report", tc.url); len(got) != tc.want {
			t.Errorf("%s: %d links, want %d: %+v", tc.name, len(got), tc.want, got)
		}
	}
}

// A card is full when the supervisor's links, the legacy one counted once, number MaxLinks: a caller learns it without
// reading any session.
func TestCardFull(t *testing.T) {
	link := func(n string) Link { return Link{Label: "L" + n, URL: "https://example.com/" + n} }
	for _, tc := range []struct {
		name   string
		legacy string
		links  []Link
		want   bool
	}{
		{"nothing attached", "", nil, false},
		{"three links", "", []Link{link("a"), link("b"), link("c")}, false},
		{"four links", "", []Link{link("a"), link("b"), link("c"), link("d")}, true},
		{"three links and a separate legacy link", "https://example.com/pr", []Link{link("a"), link("b"), link("c")}, true},
		{"three links whose first is the legacy link", " https://example.com/a ", []Link{link("a"), link("b"), link("c")}, false},
	} {
		if got := CardFull(tc.legacy, tc.links); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// script writes a Claude Code transcript as the runtime does, one line a minute from the moment the task took the
// session: the user's prompts, the Agent's messages, its report calls with the hub's answers, and the line the
// runtime ends a turn with. All content is made up.
type script struct {
	t     *testing.T
	lines []string
}

func (s *script) line(fields map[string]any) {
	s.t.Helper()
	fields["uuid"] = "line-" + strconv.Itoa(len(s.lines)+1)
	fields["timestamp"] = at(len(s.lines) + 1).Format(time.RFC3339)
	raw, err := json.Marshal(fields)
	if err != nil {
		s.t.Fatal(err)
	}
	s.lines = append(s.lines, string(raw))
}

func (s *script) message(role string, content any) {
	s.line(map[string]any{"type": role, "message": map[string]any{"role": role, "content": content}})
}

func (s *script) prompt(text string) { s.message("user", text) }

func (s *script) say(text string) {
	s.message("assistant", []map[string]any{{"type": "text", "text": text}})
}

// reportToolName is the hub's report tool as Claude Code names it in a session.
const reportToolName = "mcp__persona__report_to_supervisor"

// call is the Agent's call of the tool name.
func (s *script) call(id, name string, input map[string]any) {
	s.message("assistant", []map[string]any{{"type": "tool_use", "id": id, "name": name, "input": input}})
}

// answer is what came back for call id, as the runtime writes a tool's result: content is its array of text blocks,
// or one plain string. failed marks it as an error.
func (s *script) answer(id string, content any, failed bool) {
	s.message("user", []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": failed}})
}

// chunks is text as a real session writes a tool's successful result: an array of text blocks, here the first line
// and what follows it.
func chunks(text string) []map[string]any {
	first, rest, more := strings.Cut(text, "\n")
	blocks := []map[string]any{{"type": "text", "text": first}}
	if more {
		blocks = append(blocks, map[string]any{"type": "text", "text": rest})
	}
	return blocks
}

// report is a report_to_supervisor call with the hub's answer, in text blocks; failed marks the answer as an error.
func (s *script) report(id string, input map[string]any, answer string, failed bool) {
	s.call(id, reportToolName, input)
	s.answer(id, chunks(answer), failed)
}

// end is the line the runtime writes when a turn is over. It names the line before it as its parent: the transcript
// reader takes a turn end without one for no end at all.
func (s *script) end() {
	s.line(map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": 1000, "parentUuid": "line-" + strconv.Itoa(len(s.lines))})
}

// page is what a node answers session.items with for the transcript: the transcript reader's page of the newest
// turns, sent as JSON and read as the hub reads it. (What else a node does to a page, tool titles and timing notes,
// leaves the messages' text alone and is not repeated here.)
func (s *script) page() Page {
	s.t.Helper()
	path := filepath.Join(s.t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(s.lines, "\n")+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
	file := transcript.NewFile(path)
	if _, err := file.Refresh(); err != nil {
		s.t.Fatal(err)
	}
	items, more, _ := file.PageTurns(0, ReportReadTurns, 2000)
	wire, err := json.Marshal(map[string]any{"items": items, "has_more": more})
	if err != nil {
		s.t.Fatal(err)
	}
	var page Page
	if err := json.Unmarshal(wire, &page); err != nil {
		s.t.Fatal(err)
	}
	return page
}

// itemOf is the id the transcript reader gave the Agent's message text, "" when the page has no such message.
func itemOf(page Page, text string) string {
	for _, it := range page.Items {
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) == text {
			return it.ID
		}
	}
	return ""
}

const (
	handInTodo   = "todo_1"
	handInBody   = "## Picnic checklist: what changed\n\n1. Food, gear and paperwork are now three groups.\n2. The duplicate sunscreen entry is gone.\n\nChecked by reading the list top to bottom twice."
	handInLine   = "Picnic checklist: what changed"
	handInAnswer = "Reported to your supervisor."
	confirmation = "已交。" // i18n-ignore: the confirmation the real task's Agent answered with
)

var (
	plainDone    = map[string]any{"kind": "done", "text": "Checklist tidied: three groups, one duplicate removed."}
	fullDone     = map[string]any{"kind": "done", "text": "Checklist tidied: three groups, one duplicate removed.", "full_report": true}
	handInOwn    = []Binding{{Machine: "mac", Session: "s1", LinkedAt: at(0)}}
	firstReceipt = Receipt(handInTodo, "mac", "s1", "", at(2))
	nextReceipt  = Receipt(handInTodo, "mac", "s1", "", at(9))
)

// handedIn is the real task's sequence with the new field: the Agent hands in a full report (the hub answers with a
// receipt) and writes it as ordinary text, the runtime ends the turn, and a later turn reports done again, without
// the field, and answers with a short confirmation.
func handedIn(t *testing.T) *script {
	s := &script{t: t}
	s.prompt("Tidy the picnic checklist and report back.")
	s.report("toolu_1", fullDone, WithReceipt(handInAnswer, handInTodo, firstReceipt), false)
	s.say(handInBody)
	s.end()
	s.prompt("Is the checklist handed in?")
	s.report("toolu_2", plainDone, handInAnswer, false)
	s.say(confirmation)
	s.end()
	return s
}

func latestOn(page Page, expect string) (FinalReport, bool) {
	return LatestFinalReport(context.Background(), handInTodo, expect, handInOwn, func(context.Context, Binding) (Page, bool) { return page, true })
}

// A hand-in from before the hub gave receipts, or one whose Agent did not say its reply is the full report, carries no
// work report block unless the Agent was asked for one, and the transcript reader adds none. Its done reports say
// which turns handed the work in, and each of those turns ends with a reply: the report in one, a confirmation in the
// other. Nothing says which reply is the report, so neither is linked, and such history cannot be given receipts
// afterwards. With the block, the same sequence names the report and not the confirmation after it.
func TestLatestFinalReportOnAHandInWithoutAReceipt(t *testing.T) {
	write := func(report string) Page {
		s := &script{t: t}
		s.prompt("Tidy the picnic checklist and report back.")
		s.report("toolu_1", plainDone, handInAnswer, false)
		s.say(report)
		s.end()
		s.prompt("Is the checklist handed in?")
		s.report("toolu_2", plainDone, handInAnswer, false)
		s.say(confirmation)
		s.end()
		page := s.page()
		reports := 0
		for _, it := range page.Items {
			var input struct{ Kind string }
			if it.Kind == proto.KindToolUse && strings.HasSuffix(it.ToolName, reportTool) && json.Unmarshal(it.ToolInput, &input) == nil && input.Kind == "done" {
				reports++
			}
		}
		if reports != 2 || itemOf(page, report) == "" || itemOf(page, confirmation) == "" || page.HasMore {
			t.Fatalf("read %d done reports, the report as %q, the confirmation as %q (more %v): want both turns as they were written",
				reports, itemOf(page, report), itemOf(page, confirmation), page.HasMore)
		}
		return page
	}
	plain := write(handInBody)
	if slices.ContainsFunc(plain.Items, func(it proto.Item) bool { return hasReportHeading(it.Text) || strings.Contains(it.Text, receiptLead) }) {
		t.Fatal("the transcript reader wrote a report heading or a receipt into the page")
	}
	if got, ok := latestOn(plain, ""); ok {
		t.Errorf("report %+v for an ordinary report and a later confirmation, want none: nothing names the report", got)
	}
	marked := write(handInBody + "\n\n" + workReport)
	got, ok := latestOn(marked, "")
	if !ok || got.ItemID != itemOf(marked, handInBody+"\n\n"+workReport) || got.Line != handInLine || got.Receipt != "" {
		t.Errorf("report %+v (ok %v), want the message that carries the block", got, ok)
	}
}

// The hub names a full report by its receipt: the Agent's last message after the hub's answer, in the turn the
// runtime ended. A later turn that reports done without the field and only confirms does not replace it; a newer full
// report does.
func TestLatestFinalReportNamesAFullReportHandedIn(t *testing.T) {
	page := handedIn(t).page()
	reply := itemOf(page, handInBody)
	if reply == "" || itemOf(page, confirmation) == "" || page.HasMore {
		t.Fatalf("page %+v, want the report and the confirmation as they were written", page.Items)
	}
	for _, expect := range []string{"", firstReceipt} {
		got, ok := latestOn(page, expect)
		if !ok || got.ItemID != reply || got.Receipt != firstReceipt || got.Line != handInLine || got.Session != "s1" {
			t.Errorf("expecting %q: report %+v (ok %v), want message %q, not the confirmation after it", expect, got, ok, reply)
		}
	}

	const second = "## Picnic checklist: second pass\n\nThe paperwork group now lists the park permit."
	s := handedIn(t)
	s.prompt("Add the park permit.")
	s.report("toolu_3", fullDone, WithReceipt(handInAnswer, handInTodo, nextReceipt), false)
	s.report("toolu_4", fullDone, WithReceipt(handInAnswer, handInTodo, nextReceipt), false) // the same hand-in, said twice
	s.say(second)
	s.end()
	page = s.page()
	if got, ok := latestOn(page, nextReceipt); !ok || got.ItemID != itemOf(page, second) || got.Receipt != nextReceipt {
		t.Errorf("report %+v (ok %v), want the newer full report %q", got, ok, itemOf(page, second))
	}
}

// What does not name a message names none, and never falls back to an older report or to whatever message is nearby.
func TestLatestFinalReportDoesNotGuessAHandIn(t *testing.T) {
	const second = "## Picnic checklist: second pass\n\nThe paperwork group now lists the park permit."
	receipt := WithReceipt(handInAnswer, handInTodo, nextReceipt)
	for _, tc := range []struct {
		name   string
		expect string
		write  func(s *script)
	}{
		{"a receipt for another task, in a session it used before", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.report("toolu_1", fullDone, WithReceipt(handInAnswer, "todo_2", Receipt("todo_2", "mac", "s1", "", at(2))), false)
			s.say(handInBody)
			s.end()
		}},
		{"a newer hand-in the hub refused", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.report("toolu_3", fullDone, "Too many reports; try again in a minute.", true)
			s.say(second)
			s.end()
		}},
		{"a newer hand-in an older hub answered without a receipt", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.report("toolu_3", fullDone, handInAnswer, false)
			s.say(second)
			s.end()
		}},
		{"a newer hand-in whose turn has not ended in the transcript", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.report("toolu_3", fullDone, receipt, false)
			s.say(second)
		}},
		{"a newer hand-in with no message after the receipt", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.say(second)
			s.report("toolu_3", fullDone, receipt, false)
			s.end()
		}},
		{"a newer hand-in whose turn another prompt cut short", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.report("toolu_3", fullDone, receipt, false)
			s.say(second)
			s.prompt("Stop, the permit is already listed.")
			s.say("Understood.")
			s.end()
		}},
		{"a newer hand-in still unanswered when its turn ended, the receipt arriving in the next turn", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.call("toolu_3", reportToolName, fullDone)
			s.end()
			s.answer("toolu_3", chunks(receipt), false)
			s.say(confirmation)
			s.end()
		}},
		{"a newer hand-in still unanswered when another prompt came, the receipt arriving after it", "", func(s *script) {
			s.prompt("Add the park permit.")
			s.call("toolu_3", reportToolName, fullDone)
			s.prompt("Is the permit listed?")
			s.answer("toolu_3", chunks(receipt), false)
			s.say(confirmation)
			s.end()
		}},
		{"the only hand-in, unanswered when its turn ended, the receipt arriving in the next turn", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.call("toolu_1", reportToolName, fullDone)
			s.end()
			s.answer("toolu_1", chunks(WithReceipt(handInAnswer, handInTodo, firstReceipt)), false)
			s.say(confirmation)
			s.end()
		}},
		{"the only hand-in, unanswered when another prompt came, the receipt arriving after it", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.call("toolu_1", reportToolName, fullDone)
			s.prompt("Is the checklist handed in?")
			s.answer("toolu_1", chunks(WithReceipt(handInAnswer, handInTodo, firstReceipt)), false)
			s.say(confirmation)
			s.end()
		}},
		{"a late receipt that the hub expects, too", firstReceipt, func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.call("toolu_1", reportToolName, fullDone)
			s.prompt("Is the checklist handed in?")
			s.answer("toolu_1", chunks(WithReceipt(handInAnswer, handInTodo, firstReceipt)), false)
			s.say(confirmation)
			s.end()
		}},
		{"the only hand-in, made through another server's tool of the same name", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.call("toolu_1", "mcp__notes__report_to_supervisor", fullDone)
			s.answer("toolu_1", chunks(WithReceipt(handInAnswer, handInTodo, firstReceipt)), false)
			s.say(handInBody)
			s.end()
		}},
		{"the only hand-in, made through a tool whose name only ends like the report tool's", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.call("toolu_1", "mcp__persona__draft_report_to_supervisor", fullDone)
			s.answer("toolu_1", chunks(WithReceipt(handInAnswer, handInTodo, firstReceipt)), false)
			s.say(handInBody)
			s.end()
		}},
		{"a receipt that is not of the hub's shape", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.report("toolu_1", fullDone, WithReceipt(handInAnswer, handInTodo, "see the reply below"), false)
			s.say(handInBody)
			s.end()
		}},
		{"a hand-in the hub accepted that the transcript does not show yet", nextReceipt, func(*script) {}},
		{"a receipt the Agent wrote itself, on a report without the field", "", func(s *script) {
			s.lines = nil
			s.prompt("Tidy the picnic checklist and report back.")
			s.report("toolu_1", plainDone, handInAnswer, false)
			s.say(WithReceipt(handInBody, handInTodo, firstReceipt))
			s.end()
		}},
	} {
		s := handedIn(t)
		tc.write(s)
		if got, ok := latestOn(s.page(), tc.expect); ok {
			t.Errorf("%s: report %+v, want none", tc.name, got)
		}
	}

	// A message the page clipped, and one with no id to open, are not linked either.
	for name, spoil := range map[string]func(*proto.Item){
		"clipped": func(it *proto.Item) { it.FullSize = 1 << 20 },
		"no id":   func(it *proto.Item) { it.ID = "" },
	} {
		page := handedIn(t).page()
		for i := range page.Items {
			if strings.TrimSpace(page.Items[i].Text) == handInBody {
				spoil(&page.Items[i])
			}
		}
		if got, ok := latestOn(page, ""); ok {
			t.Errorf("%s: report %+v, want none", name, got)
		}
	}

	// A wake begins a turn as a prompt does, and the user's stop ends one: a hand-in still unanswered then names
	// nothing, wherever its receipt arrives afterwards.
	for name, turn := range map[string]func(*proto.Item){
		"a wake":          func(it *proto.Item) { it.Role, it.Kind, it.Wake = "", proto.KindNotice, true },
		"the user's stop": func(it *proto.Item) { it.Role, it.Kind, it.Text = "", proto.KindNotice, transcript.InterruptedNotice },
	} {
		const boundary = "Is the checklist handed in?"
		s := &script{t: t}
		s.prompt("Tidy the picnic checklist and report back.")
		s.call("toolu_1", reportToolName, fullDone)
		s.prompt(boundary)
		s.answer("toolu_1", chunks(WithReceipt(handInAnswer, handInTodo, firstReceipt)), false)
		s.say(confirmation)
		s.end()
		page, turned := s.page(), false
		for i := range page.Items {
			if it := &page.Items[i]; it.Role == "user" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) == boundary {
				turn(it)
				turned = true
			}
		}
		if got, ok := latestOn(page, ""); ok || !turned {
			t.Errorf("%s (written %v): report %+v, want none", name, turned, got)
		}
	}
}

// The Agent's call, the hub's receipt, the report and the end of its turn are one hand-in only when each has a time
// inside the task's hold on the session: a task that took the session after the receipt, or let it go before the
// report or before the runtime ended the turn, has no report there, and neither has a turn whose end carries no time.
// With an older report in the session the card links nothing rather than that one. A report known by its block needs
// no turn end, as before.
func TestLatestFinalReportKeepsAHandInWithinTheHold(t *testing.T) {
	latest := func(page Page, own Binding) (FinalReport, bool) {
		return LatestFinalReport(context.Background(), handInTodo, "", []Binding{own}, func(context.Context, Binding) (Page, bool) { return page, true })
	}
	// The first turn: the call is written at minute 2, the receipt at 3, the report at 4 and the turn's end at 5.
	page := handedIn(t).page()
	for name, own := range map[string]Binding{
		"linked after the receipt":                 {Machine: "mac", Session: "s1", LinkedAt: at(3).Add(30 * time.Second)},
		"released before the report":               {Machine: "mac", Session: "s1", LinkedAt: at(0), ReleasedAt: at(3).Add(30 * time.Second)},
		"released before the runtime ended a turn": {Machine: "mac", Session: "s1", LinkedAt: at(0), ReleasedAt: at(4).Add(30 * time.Second)},
	} {
		if got, ok := latest(page, own); ok {
			t.Errorf("%s: report %+v, want none", name, got)
		}
	}

	// A newer hand-in after the one the first turn placed: call at minute 12, receipt at 13, report at 14, end at 15.
	const second = "## Picnic checklist: second pass\n\nThe paperwork group now lists the park permit."
	s := handedIn(t)
	s.prompt("Add the park permit.")
	s.report("toolu_3", fullDone, WithReceipt(handInAnswer, handInTodo, nextReceipt), false)
	s.say(second)
	s.end()
	whole := s.page()
	if got, ok := latest(whole, handInOwn[0]); !ok || got.ItemID != itemOf(whole, second) || !got.At.Equal(at(14)) {
		t.Fatalf("report %+v (ok %v), want the newer report written at minute 14", got, ok)
	}
	untimed := Page{Items: slices.Clone(whole.Items), HasMore: whole.HasMore}
	ends := 0
	for i := range untimed.Items {
		if it := &untimed.Items[i]; it.Kind == turnEndKind && it.TS.Equal(at(15)) {
			it.TS = time.Time{}
			ends++
		}
	}
	if ends != 1 {
		t.Fatalf("%d turn ends at minute 15 in %+v, want the newer turn's", ends, whole.Items)
	}
	for name, tc := range map[string]struct {
		page Page
		own  Binding
	}{
		"the newer report released before the runtime ended its turn": {whole, Binding{Machine: "mac", Session: "s1", LinkedAt: at(0), ReleasedAt: at(14).Add(30 * time.Second)}},
		"the newer turn's end without a time":                         {untimed, handInOwn[0]},
	} {
		if got, ok := latest(tc.page, tc.own); ok {
			t.Errorf("%s: report %+v, want none, not the older report either", name, got)
		}
	}

	// The block names its message by itself: the same release, between the report and its turn's end, keeps the link.
	marked := &script{t: t}
	marked.prompt("Tidy the picnic checklist and report back.")
	marked.report("toolu_1", plainDone, handInAnswer, false)
	marked.say(handInBody + "\n\n" + workReport)
	marked.end()
	block := marked.page()
	released := Binding{Machine: "mac", Session: "s1", LinkedAt: at(0), ReleasedAt: at(4).Add(30 * time.Second)}
	if got, ok := latest(block, released); !ok || got.ItemID != itemOf(block, handInBody+"\n\n"+workReport) || got.Receipt != "" {
		t.Errorf("report %+v (ok %v), want the message that carries the block", got, ok)
	}
}

// The hub's receipt is read from a tool's result as a runtime writes it: an array of text blocks, one or several (a
// real session's successful result), or a plain string. A report made through the folded Persona tool call counts as
// one made directly.
func TestLatestFinalReportReadsTheReceiptAsRuntimesWriteIt(t *testing.T) {
	answer := WithReceipt(handInAnswer, handInTodo, firstReceipt)
	folded := map[string]any{"name": reportTool, "arguments": fullDone}
	for _, tc := range []struct {
		name, tool string
		input      map[string]any
		content    any
	}{
		{"one text block", reportToolName, fullDone, []map[string]any{{"type": "text", "text": answer}}},
		{"several text blocks", reportToolName, fullDone, chunks(answer)},
		{"a plain string", reportToolName, fullDone, answer},
		{"a folded call", "mcp__persona__persona_tool_call", folded, chunks(answer)},
	} {
		s := &script{t: t}
		s.prompt("Tidy the picnic checklist and report back.")
		s.call("toolu_1", tc.tool, tc.input)
		s.answer("toolu_1", tc.content, false)
		s.say(handInBody)
		s.end()
		page := s.page()
		if got, ok := latestOn(page, firstReceipt); !ok || got.ItemID == "" || got.ItemID != itemOf(page, handInBody) || got.Receipt != firstReceipt {
			t.Errorf("%s: report %+v (ok %v), want the message %q after the receipt", tc.name, got, ok, itemOf(page, handInBody))
		}
	}
}

// A tool of another server that shares the report tool's name hands nothing in, whatever its result says: the task's
// report stays the one the hub gave its receipt for.
func TestLatestFinalReportIgnoresAnotherServersTool(t *testing.T) {
	const second = "## Picnic checklist: second pass\n\nThe paperwork group now lists the park permit."
	s := handedIn(t)
	s.prompt("Add the park permit.")
	s.call("toolu_3", "mcp__notes__report_to_supervisor", fullDone)
	s.answer("toolu_3", chunks(WithReceipt(handInAnswer, handInTodo, nextReceipt)), false)
	s.say(second)
	s.end()
	page := s.page()
	if got, ok := latestOn(page, ""); !ok || got.ItemID != itemOf(page, handInBody) || got.Receipt != firstReceipt {
		t.Errorf("report %+v (ok %v), want the report handed in to the hub, %q", got, ok, itemOf(page, handInBody))
	}
}

// A receipt is the hub's own: one per hand-in, the same when a report is delivered again, and read back only for the
// task it was given for.
func TestReceipt(t *testing.T) {
	first := Receipt("todo_1", "mac", "s1", "report-1", at(1))
	if again := Receipt("todo_1", "mac", "s1", "report-1", at(5)); again != first || first == "" {
		t.Errorf("the same report delivered again: %q, want %q", again, first)
	}
	for name, other := range map[string]string{
		"another report":  Receipt("todo_1", "mac", "s1", "report-2", at(1)),
		"another task":    Receipt("todo_2", "mac", "s1", "report-1", at(1)),
		"another session": Receipt("todo_1", "mac", "s2", "report-1", at(1)),
		"a later time":    Receipt("todo_1", "mac", "s1", "", at(2)),
	} {
		if other == first || other == Receipt("todo_1", "mac", "s1", "", at(1)) {
			t.Errorf("%s: receipt %q is not its own", name, other)
		}
	}
	answer := WithReceipt("Reported.\nYour supervisor reviews it.", "todo_1", first)
	if got := receiptIn(answer, "todo_1"); got != first {
		t.Errorf("receipt %q read from %q, want %q", got, answer, first)
	}
	if got := receiptIn(answer, "todo_2") + receiptIn("Reported.", "todo_1") + receiptIn(receiptLead+"todo_1 ", "todo_1"); got != "" {
		t.Errorf("receipt %q read where there is none", got)
	}
}
