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
		got, ok := LatestFinalReport(context.Background(), tc.bound, func(_ context.Context, b Binding) (Page, bool) {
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
	if got, ok := LatestFinalReport(context.Background(), bound, read); ok {
		t.Errorf("report %+v with a held session unread, want none", got)
	}
	if strings.Join(asked, ",") != "s4,s3,s2" {
		t.Errorf("read %v, want the three newest links, newest first", asked)
	}
	// The same, with the oldest session let go before the report was written: it cannot hold a newer one.
	asked, bound[0].ReleasedAt = nil, at(5)
	if got, ok := LatestFinalReport(context.Background(), bound, read); !ok || got.Session != "s4" || len(asked) != ReportMaxReads {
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
	if got, ok := LatestFinalReport(ctx, bound, read); ok || strings.Join(asked, ",") != "s2" {
		t.Errorf("report %+v (ok %v) after reading %v, want none after the one read the time allowed", got, ok, asked)
	}
	asked = nil
	if got, ok := LatestFinalReport(ctx, bound, read); ok || len(asked) != 0 {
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
		got, ok := LatestFinalReport(context.Background(), []Binding{{Machine: "mac", Session: "s1", LinkedAt: at(0)}}, func(context.Context, Binding) (Page, bool) {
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

// handIn is the transcript a real task's Agent left behind, with made-up content, as Claude Code writes it: the Agent
// reports done to its supervisor and then writes report as its reply; a later turn reports done again and answers
// with a short confirmation. minutes are counted from the moment the task took the session.
func handIn(t *testing.T, report string) []string {
	t.Helper()
	written := 0
	line := func(role string, content any) string {
		written++
		message := map[string]any{"role": role, "content": content}
		raw, err := json.Marshal(map[string]any{"type": role, "uuid": "line-" + strconv.Itoa(written), "timestamp": at(written).Format(time.RFC3339), "message": message})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	say := func(text string) string {
		return line("assistant", []map[string]any{{"type": "text", "text": text}})
	}
	reportDone := func(id, text string) []string {
		input := map[string]any{"kind": "done", "text": text}
		return []string{
			line("assistant", []map[string]any{{"type": "tool_use", "id": id, "name": "mcp__persona__report_to_supervisor", "input": input}}),
			line("user", []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": "Reported to your supervisor."}}),
		}
	}
	lines := []string{line("user", "Tidy the picnic checklist and report back.")}
	lines = append(lines, reportDone("toolu_1", "Checklist tidied: three groups, one duplicate removed.")...)
	lines = append(lines, say(report), line("user", "Is the checklist handed in?"))
	lines = append(lines, reportDone("toolu_2", "Handed in.")...)
	return append(lines, say("已交。")) // i18n-ignore: the confirmation the real task's Agent answered with
}

// nodePage is what a node answers session.items with for a transcript: the transcript reader's page of the newest
// turns, sent as JSON and read as the hub reads it. (What else a node does to a page, tool titles and timing notes,
// leaves the messages' text alone and is not repeated here.)
func nodePage(t *testing.T, lines []string) Page {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := transcript.NewFile(path)
	if _, err := file.Refresh(); err != nil {
		t.Fatal(err)
	}
	items, more, _ := file.PageTurns(0, ReportReadTurns, 2000)
	wire, err := json.Marshal(map[string]any{"items": items, "has_more": more})
	if err != nil {
		t.Fatal(err)
	}
	var page Page
	if err := json.Unmarshal(wire, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

// A real hand-in carries no work report block unless the Agent was asked for one, and the transcript reader adds
// none. Its done reports say which turns handed the work in, and each of those turns ends with a reply: the report in
// one, a confirmation in the other. Nothing in the transcript says which reply is the report, so neither is linked.
// With the block, the same sequence names the report and not the confirmation after it.
func TestLatestFinalReportOnARealHandIn(t *testing.T) {
	const body = "## Picnic checklist: what changed\n\n1. Food, gear and paperwork are now three groups.\n2. The duplicate sunscreen entry is gone.\n\nChecked by reading the list top to bottom twice."
	own := []Binding{{Machine: "mac", Session: "s1", LinkedAt: at(0)}}
	// read answers page for the task's session after checking that it holds the sequence as it was written.
	read := func(report string) (func(context.Context, Binding) (Page, bool), string) {
		page := nodePage(t, handIn(t, report))
		reports, replies, reportID := 0, 0, ""
		for _, it := range page.Items {
			var input struct{ Kind string }
			switch {
			case it.Kind == proto.KindToolUse && strings.HasSuffix(it.ToolName, "report_to_supervisor"):
				if json.Unmarshal(it.ToolInput, &input) == nil && input.Kind == "done" {
					reports++
				}
			case it.Role == "assistant" && it.Kind == proto.KindText:
				replies++
				if strings.TrimSpace(it.Text) == report {
					reportID = it.ID
				}
			}
		}
		if reports != 2 || replies != 2 || reportID == "" || page.HasMore {
			t.Fatalf("read %d done reports and %d replies, the report as %q (more %v): want both turns as they were written", reports, replies, reportID, page.HasMore)
		}
		return func(context.Context, Binding) (Page, bool) { return page, true }, reportID
	}
	plain, _ := read(body)
	if page, _ := plain(context.Background(), own[0]); slices.ContainsFunc(page.Items, func(it proto.Item) bool { return hasReportHeading(it.Text) }) {
		t.Fatal("the transcript reader wrote a report heading into a message")
	}
	if got, ok := LatestFinalReport(context.Background(), own, plain); ok {
		t.Errorf("report %+v for an ordinary report and a later confirmation, want none: nothing names the report", got)
	}
	marked, reportID := read(body + "\n\n" + workReport)
	got, ok := LatestFinalReport(context.Background(), own, marked)
	if !ok || got.ItemID != reportID || got.Line != "Picnic checklist: what changed" {
		t.Errorf("report %+v (ok %v), want message %q that carries the block", got, ok, reportID)
	}
}
