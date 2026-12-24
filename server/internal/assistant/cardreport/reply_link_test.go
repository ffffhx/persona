package cardreport

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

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

func TestWithReplyLink(t *testing.T) {
	const reply = "https://hub.example.com/s/mac/sess?at=item-9"
	link := func(n string) Link { return Link{Label: "L" + n, URL: "https://example.com/" + n} }

	// The supervisor attached nothing: the reply is the card's link, labelled and marked as a report.
	got := WithReplyLink("", nil, "Agent's full reply: Findings", reply)
	if len(got) != 1 || got[0] != (Link{Label: "Agent's full reply: Findings", URL: reply, Kind: proto.TodoCardLinkKindReport}) {
		t.Fatalf("with no links: %+v", got)
	}

	// It is added after the supervisor's links, which stay as they were; the input is not written to.
	own := []Link{link("a"), link("b")}
	got = WithReplyLink(own[0].URL, own, "reply", reply)
	if len(got) != 3 || got[0] != own[0] || got[1] != own[1] || got[2].URL != reply || len(own) != 2 {
		t.Fatalf("after the supervisor's links: %+v (input %+v)", got, own)
	}

	// A long label is clipped to the card's label budget.
	got = WithReplyLink("", nil, strings.Repeat("word ", 40), reply)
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
		{"no reply address", "", []Link{link("a")}, "", 1},
		{"already the legacy link", reply, nil, reply, 0},
		{"already among the links", "", []Link{link("a"), {Label: "Reply", URL: reply}}, reply, 2},
		{"four links fill the card", "", []Link{link("a"), link("b"), link("c"), link("d")}, reply, 4},
		{"three links and a separate legacy link fill the card", "https://example.com/pr", []Link{link("a"), link("b"), link("c")}, reply, 3},
		{"three links whose first is the legacy link leave room", "https://example.com/a", []Link{link("a"), link("b"), link("c")}, reply, 4},
		{"two links and a separate legacy link leave room", "https://example.com/pr", []Link{link("a"), link("b")}, reply, 3},
	} {
		if got := WithReplyLink(tc.legacy, tc.links, "reply", tc.url); len(got) != tc.want {
			t.Errorf("%s: %d links, want %d: %+v", tc.name, len(got), tc.want, got)
		}
	}
}
