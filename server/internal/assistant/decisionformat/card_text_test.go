package decisionformat_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A record's headline leads the first screen; an older record without one falls back to its reason, and what the
// budget cuts off leads the folded detail, ahead of the evidence.
func TestHeadlineAndDetail(t *testing.T) {
	if head, detail := decisionformat.HeadlineAndDetail("Ship behind a flag?", "The long reason", "Logs attached"); head != "Ship behind a flag?" || detail != "Logs attached" {
		t.Errorf("with a headline: %q, %q", head, detail)
	}
	if head, detail := decisionformat.HeadlineAndDetail(" \n", "Only a reason", ""); head != "Only a reason" || detail != "" {
		t.Errorf("without a headline: %q, %q", head, detail)
	}
	last := "The third sentence says what the owner has to weigh before choosing."
	long := "The first sentence says what happened to the release this morning. The second sentence says why it matters. " + last
	head, detail := decisionformat.HeadlineAndDetail("", long, "Logs attached")
	if head == "" || utf8.RuneCountInString(head) > decisionformat.HeadlineMaxRunes || !strings.HasPrefix(long, head[:20]) {
		t.Errorf("a long reason's headline %q does not fit the first screen", head)
	}
	if !strings.Contains(detail, last) || !strings.HasSuffix(detail, "Logs attached") {
		t.Errorf("a long reason's folded detail lost the rest or the evidence: %q", detail)
	}
}

// The verdict line is the outcome's label alone, or the label and the reason, in the reader's language.
func TestVerdictLine(t *testing.T) {
	for _, tc := range []struct {
		lang            i18n.Lang
		outcome, reason string
		want            string
	}{
		{i18n.En, "done", "", "✅ Done"},
		{i18n.En, "done", "shipped behind a flag", "✅ Done: shipped behind a flag"},
		{i18n.En, "decide", "Ship behind a flag?", "🤔 Needs your decision: Ship behind a flag?"},
		{i18n.ZhHans, "cannot", "没有权限", "⛔ 做不了：没有权限"},
		{i18n.ZhHans, "decide", "", "🤔 要你拍板"},
		{i18n.Ja, "cannot", "権限がありません", "⛔ できません：権限がありません"},
		{i18n.Ja, "decide", "", "🤔 あなたの判断が必要です"},
	} {
		if got := decisionformat.VerdictLine(tc.lang, tc.outcome, tc.reason); got != tc.want {
			t.Errorf("VerdictLine(%s, %q, %q) = %q, want %q", tc.lang, tc.outcome, tc.reason, got, tc.want)
		}
	}
}

// A decision's verdict line stays inside the first screen: one that fits is left alone, and one that does not is cut at
// a safe point with the rest moved in front of the folded detail.
func TestFitDecisionVerdict(t *testing.T) {
	if line, folded := decisionformat.FitDecisionVerdict(i18n.En, "Ship behind a flag?", "Logs attached"); line != "🤔 Needs your decision: Ship behind a flag?" || folded != "Logs attached" {
		t.Errorf("a short headline: %q, %q", line, folded)
	}
	if line, folded := decisionformat.FitDecisionVerdict(i18n.ZhHans, "", ""); line != "🤔 要你拍板" || folded != "" {
		t.Errorf("no headline: %q, %q", line, folded)
	}
	last := "The third sentence says what the owner has to weigh before choosing an option."
	long := "The first sentence says what happened to the release early this morning. The second sentence says why that matters to everyone. " + last
	line, folded := decisionformat.FitDecisionVerdict(i18n.En, long, "Logs attached")
	budget := decisionformat.HeadlineMaxRunes + decisionformat.CardVerdictPrefixMargin
	if n := utf8.RuneCountInString(line); n > budget || !strings.HasPrefix(line, "🤔 Needs your decision: The first sentence") {
		t.Errorf("a long headline's verdict line is %d runes (budget %d): %q", n, budget, line)
	}
	if !strings.Contains(folded, last) || !strings.HasSuffix(folded, "Logs attached") {
		t.Errorf("a long headline's folded detail lost the rest or the evidence: %q", folded)
	}
}

// A recommend line that fits is shown whole; a longer one is cut for the first screen and handed back whole for the
// folded details.
func TestFitRecommend(t *testing.T) {
	if line, cut := decisionformat.FitRecommend("Recommended: Ship now"); line != "Recommended: Ship now" || cut != "" {
		t.Errorf("a short recommend line: %q, %q", line, cut)
	}
	if line, cut := decisionformat.FitRecommend(""); line != "" || cut != "" {
		t.Errorf("no recommend line: %q, %q", line, cut)
	}
	long := "Recommended: " + strings.TrimSpace(strings.Repeat("ship the smaller change first ", 8))
	line, cut := decisionformat.FitRecommend(long)
	if n := utf8.RuneCountInString(line); line == "" || n > decisionformat.CardRecommendMaxRunes || !strings.HasPrefix(line, "Recommended: ship the smaller") {
		t.Errorf("a long recommend line is %d runes on the first screen: %q", n, line)
	}
	if cut != long {
		t.Errorf("the folded details get %q, want the whole line", cut)
	}
}

// The meta line keeps what fits, in order, counts the separator between two parts, skips empty lines and escapes what
// it keeps; a part that does not fit leaves the room to the shorter ones after it.
func TestFitMeta(t *testing.T) {
	meta, shown := decisionformat.FitMeta("Decide by 12-25 18:00", "", "Cost of waiting: a *day*", "From the main conversation")
	if want := []string{"Decide by 12-25 18:00", "Cost of waiting: a &#42;day&#42;", "From the main conversation"}; !slices.Equal(meta, want) {
		t.Errorf("meta %q, want %q", meta, want)
	}
	if want := []bool{true, false, true, true}; !slices.Equal(shown, want) {
		t.Errorf("shown %v, want %v", shown, want)
	}

	room := decisionformat.CardMetaMaxRunes - 10
	meta, shown = decisionformat.FitMeta(strings.Repeat("a", room), "bbbbbbbb", "ccccccc")
	if want := []string{strings.Repeat("a", room), "ccccccc"}; !slices.Equal(meta, want) {
		t.Errorf("with ten runes left, meta %q, want %q", meta, want)
	}
	if want := []bool{true, false, true}; !slices.Equal(shown, want) {
		t.Errorf("with ten runes left, shown %v, want %v", shown, want)
	}

	whole := strings.Repeat("b", decisionformat.CardMetaMaxRunes)
	meta, shown = decisionformat.FitMeta(whole+"b", whole)
	if !slices.Equal(meta, []string{whole}) || !slices.Equal(shown, []bool{false, true}) {
		t.Errorf("a part over the budget: meta %q, shown %v", meta, shown)
	}
	if meta, shown = decisionformat.FitMeta(); len(meta) != 0 || len(shown) != 0 {
		t.Errorf("no lines: meta %q, shown %v", meta, shown)
	}
}

// The folded sections come in the card's order, each only when it has something to say; everything but the evidence is
// escaped, the options are numbered with their full consequences, and the headings follow the reader's language.
func TestDetailsSections(t *testing.T) {
	options := []assistantwire.TodoDecisionOption{{Label: "Ship now", LeadsTo: "Users get it"}, {Label: "Wait"}}
	d := decisionformat.Details{
		Evidence:   "Logs show the retry storm started at 09:10.",
		Recommend:  "Recommended: Ship *now*",
		Options:    options,
		LeadsFull:  []string{"Users get it today, with the old limits"},
		Cost:       "a day of #errors",
		Background: "Started by the assistant on 2026-12-24, in the main conversation",
	}
	for _, tc := range []struct {
		lang i18n.Lang
		want []string
	}{
		{i18n.En, []string{
			"Logs show the retry storm started at 09:10.",
			"Recommended: Ship &#42;now&#42;",
			"**Options**\n1. Ship now: Users get it today, with the old limits\n2. Wait",
			"Cost of waiting: a day of &#35;errors",
			"**Source & context**\nStarted by the assistant on 2026-12-24, in the main conversation",
		}},
		{i18n.ZhHans, []string{
			"Logs show the retry storm started at 09:10.",
			"Recommended: Ship &#42;now&#42;",
			"**选项明细**\n1. Ship now：Users get it today, with the old limits\n2. Wait",
			"等待的代价：a day of &#35;errors",
			"**来源与上下文**\nStarted by the assistant on 2026-12-24, in the main conversation",
		}},
		{i18n.Ja, []string{
			"Logs show the retry storm started at 09:10.",
			"Recommended: Ship &#42;now&#42;",
			"**選択肢の詳細**\n1. Ship now：Users get it today, with the old limits\n2. Wait",
			"待つ場合のコスト：a day of &#35;errors",
			"**経緯・背景**\nStarted by the assistant on 2026-12-24, in the main conversation",
		}},
	} {
		if got := d.Sections(tc.lang); !slices.Equal(got, tc.want) {
			t.Errorf("%s sections:\n%q\nwant\n%q", tc.lang, got, tc.want)
		}
	}

	if got := (decisionformat.Details{}).Sections(i18n.En); len(got) != 0 {
		t.Errorf("an empty card folds %q", got)
	}
	short := decisionformat.Details{Options: options, Background: "From the main conversation"}
	want := []string{"**Options**\n1. Ship now: Users get it\n2. Wait", "**Source & context**\nFrom the main conversation"}
	if got := short.Sections(i18n.En); !slices.Equal(got, want) {
		t.Errorf("options without full consequences: %q, want %q", got, want)
	}
	open := decisionformat.Details{Evidence: "The failing call:\n```\nPOST /v1/items"}
	if got := open.Sections(i18n.En); len(got) != 1 || strings.Count(got[0], "```") != 2 {
		t.Errorf("an unclosed fence stays open in the folded evidence: %q", got)
	}
}
