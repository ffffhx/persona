package cardreport

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHub is a Hub whose machine "mac" answers session.items for session "s1" with what page gives then, sent as
// JSON as a node's answer is; down is the error it answers with instead, and reads counts its answers.
type fakeHub struct {
	t     *testing.T
	web   string
	page  func() Page
	down  error
	reads int
}

func (h *fakeHub) WebBase(context.Context) string { return h.web }

func (h *fakeHub) Call(_ context.Context, machine, method string, params, out any) error {
	asked, _ := params.(map[string]any)
	if machine != "mac" || method != assistantwire.DeviceSessionItems || asked["session_id"] != "s1" || asked["turns"] != ReportReadTurns {
		h.t.Errorf("call %s on %s with %+v, want the newest %d turns of the task's session", method, machine, params, ReportReadTurns)
	}
	if h.down != nil {
		return h.down
	}
	h.reads++
	wire, err := json.Marshal(h.page())
	if err != nil {
		return err
	}
	return json.Unmarshal(wire, out)
}

// served is a hub with a web address whose machine answers with page; reads counts those answers.
func served(t *testing.T, page func() Page) (base *fakeHub, reads *int) {
	t.Helper()
	base = &fakeHub{t: t, web: "https://hub.example.com", page: page}
	return base, &base.reads
}

// accepted is an accepted review of the hand-in task with the supervisor's links, its label in English.
func accepted(legacy string, links []Link) Acceptance {
	return Acceptance{TodoID: handInTodo, Legacy: legacy, Links: links, Bindings: handInOwn, Lang: i18n.Lang("en")}
}

// opens is the id of the message link opens in the task's session, "" when it opens anything else.
func opens(link Link) string {
	at, err := url.Parse(link.URL)
	if err != nil || link.Kind != proto.TodoCardLinkKindReport || !strings.HasPrefix(link.URL, "https://hub.example.com/s/mac/s1?") {
		return ""
	}
	return at.Query().Get("at")
}

// An accepted result the owner reads links the message that holds the task's latest complete work report, not the
// closing remark after it, labelled with one line and never carrying its text. A report the supervisor linked stands
// alone, its own links are not pushed off a full card (neither reads a session nor asks who holds one), and nothing is
// linked when no report can be placed, the hub has no web address, a machine cannot be asked, or the hub counts the
// session as another open task's.
func TestWithAgentReport(t *testing.T) {
	ctx := context.Background()
	const report = "## Vendor comparison\n\nFULL REPORT BODY\n\n" + workReport
	whole := Page{Items: []proto.Item{ask("item-1", 1, "Compare the three vendors"), say("item-9", 2, report), say("item-10", 3, "Submitted.")}}
	page := whole
	base, reads := served(t, func() Page { return page })

	links := WithAgentReport(ctx, base, accepted("", nil))
	if len(links) != 1 || opens(links[0]) != "item-9" || !strings.Contains(links[0].Label, "Vendor comparison") ||
		strings.Contains(links[0].Label, "FULL REPORT BODY") || *reads != 1 {
		t.Fatalf("links %+v after %d session reads, want the report's own message labelled with one line of it", links, *reads)
	}

	asked := 0
	watched := func(legacy string, own []Link) Acceptance {
		a := accepted(legacy, own)
		a.Holder = func(context.Context, string, string) string {
			asked++
			return handInTodo
		}
		return a
	}
	linkedReport := []Link{{Label: "Report", URL: "https://example.com/report", Kind: proto.TodoCardLinkKindReport}}
	own := []Link{{Label: "A", URL: "https://example.com/a"}, {Label: "B", URL: "https://example.com/b"},
		{Label: "C", URL: "https://example.com/c"}, {Label: "D", URL: "https://example.com/d"}}
	*reads = 0
	if got := WithAgentReport(ctx, base, watched("", linkedReport)); len(got) != 1 || got[0] != linkedReport[0] || *reads != 0 || asked != 0 {
		t.Errorf("with a report the supervisor linked: %+v after %d session reads and %d holder lookups, want it alone and neither", got, *reads, asked)
	}
	if got := WithAgentReport(ctx, base, watched("", own)); len(got) != 4 || got[3] != own[3] || *reads != 0 || asked != 0 {
		t.Errorf("a full card %+v after %d session reads and %d holder lookups, want the supervisor's four links and neither", got, *reads, asked)
	}
	one := []Link{{Label: "Pull request", URL: "https://example.com/pr/1"}}
	if got := WithAgentReport(ctx, base, watched(one[0].URL, one)); len(got) != 2 || got[0] != one[0] || opens(got[1]) != "item-9" || asked != 1 {
		t.Errorf("with the supervisor's link: %+v after %d holder lookups, want it first and the report after it", got, asked)
	}

	other := accepted("", nil)
	other.Holder = func(context.Context, string, string) string { return "todo_2" }
	if got := WithAgentReport(ctx, base, other); len(got) != 0 {
		t.Errorf("a session the hub counts as another open task's: %+v, want no link", got)
	}
	page = Page{Items: []proto.Item{whole.Items[0], whole.Items[2]}}
	if got := WithAgentReport(ctx, base, accepted("", nil)); len(got) != 0 {
		t.Errorf("with only a closing remark: %+v, want no link", got)
	}
	page = whole
	base.down = errors.New("the machine is offline")
	if got := WithAgentReport(ctx, base, accepted("", nil)); len(got) != 0 {
		t.Errorf("with a machine that cannot be asked: %+v, want no link", got)
	}
	base, reads = served(t, func() Page { return whole })
	base.web = ""
	if got := WithAgentReport(ctx, base, accepted("", one)); len(got) != 1 || got[0] != one[0] || *reads != 0 {
		t.Errorf("without a web address: %+v after %d session reads, want the supervisor's link as it was and no read", got, *reads)
	}
}

// A task's real hand-in, with made-up content, from the Agent's transcript as a node reads it to the card: the Agent
// reports done to its supervisor and then writes its report as ordinary text, and a later turn reports done again and
// answers with a short confirmation. The transcript reader adds no report heading, no message carries a work report
// block, and a done report names no message, so nothing says which message is the report: the card links neither one
// and keeps what the supervisor attached. With the block the Agent writes when it is asked for one, the same
// sequence links the report, not the confirmation after it.
func TestWithAgentReportOnAHandInWithoutAReceipt(t *testing.T) {
	ctx := context.Background()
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
		if itemOf(page, report) == "" || itemOf(page, confirmation) == "" {
			t.Fatalf("page %+v, want the report and the confirmation as they were written", page.Items)
		}
		return page
	}
	page := write(handInBody)
	base, _ := served(t, func() Page { return page })
	if got := WithAgentReport(ctx, base, accepted("", nil)); len(got) != 0 {
		t.Errorf("an ordinary report and a later confirmation: %+v, want no link, since nothing names the report", got)
	}
	own := []Link{{Label: "Pull request", URL: "https://example.com/pr/1"}}
	if got := WithAgentReport(ctx, base, accepted(own[0].URL, own)); len(got) != 1 || got[0] != own[0] {
		t.Errorf("with the supervisor's link: %+v, want it as it was", got)
	}
	const marked = handInBody + "\n\n" + workReport
	page = write(marked)
	links := WithAgentReport(ctx, base, accepted("", nil))
	if len(links) != 1 || opens(links[0]) != itemOf(page, marked) || !strings.Contains(links[0].Label, handInLine) {
		t.Fatalf("with the report block: %+v, want the report's message %q, not the confirmation after it", links, itemOf(page, marked))
	}
}

// A full report handed in, from the hub taking the Agent's report to the card. The hub answers a report it took with
// its receipt for the task and keeps that receipt as the task's latest; a report it refused gets none. The Agent
// writes the report as ordinary text and the runtime ends the turn; a later turn reports done without the field and
// only confirms. The card links the report once its turn has ended in the transcript, not before, and still does
// after the confirmation.
func TestWithAgentReportFollowsAHandIn(t *testing.T) {
	taking, receipted := HandIn(context.Background(), handInTodo, "mac", "s1", "", at(2))
	expect := HandedIn(taking)
	answer, refusal := handInAnswer, ""
	var taken error
	refused := errors.New("too many reports")
	receipted(&answer, &taken)
	receipted(&refusal, &refused)
	if expect != firstReceipt || answer != WithReceipt(handInAnswer, handInTodo, expect) || !strings.HasPrefix(answer, receiptLead+handInTodo+" ") ||
		refusal != "" || HandedIn(context.Background()) != "" {
		t.Fatalf("receipt %q on answer %q (refused: %q), want the hub's receipt on the first line of a report it took only", expect, answer, refusal)
	}

	s := &script{t: t}
	base, _ := served(t, s.page)
	card := func() []Link {
		a := accepted("", nil)
		a.Expect = expect
		return WithAgentReport(context.Background(), base, a)
	}
	s.prompt("Tidy the picnic checklist and report back.")
	s.report("toolu_1", fullDone, answer, false)
	// The hub has the hand-in before its turn is whole in the transcript: nothing is linked yet.
	if got := card(); len(got) != 0 {
		t.Errorf("before the report is written: %+v, want no link", got)
	}
	s.say(handInBody)
	if got := card(); len(got) != 0 {
		t.Errorf("before the runtime ended the turn: %+v, want no link", got)
	}
	s.end()
	linksReport := func(when string) {
		t.Helper()
		links, reply := card(), itemOf(s.page(), handInBody)
		if reply == "" || len(links) != 1 || opens(links[0]) != reply || !strings.Contains(links[0].Label, handInLine) {
			t.Fatalf("%s: links %+v, want the report's message %q", when, links, reply)
		}
	}
	linksReport("once the turn ended")

	s.prompt("Is the checklist handed in?")
	s.report("toolu_2", plainDone, handInAnswer, false)
	s.say(confirmation)
	s.end()
	linksReport("after a later turn that only confirms")
}
