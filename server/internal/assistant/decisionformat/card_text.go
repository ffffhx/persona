package decisionformat

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The text of a decision or acceptance card that depends only on the values it shows: the verdict line, what fits the
// first screen and what is folded under it. Which values a card shows, and to whom, stays with the caller.

// HeadlineAndDetail resolves a decision's first-screen headline (<= HeadlineMaxRunes) and its folded detail, for records
// that carry a headline and for older ones that carry only a reason.
func HeadlineAndDetail(headline, reason, evidenceDetail string) (head, detail string) {
	if strings.TrimSpace(headline) == "" {
		headline = reason
	}
	head, overflow := Split(headline, HeadlineMaxRunes)
	return head, AppendDetail(overflow, evidenceDetail)
}

// VerdictLine is an ask's verdict line: the outcome's label, followed by the reason when there is one.
func VerdictLine(l i18n.Lang, outcome, reason string) string {
	label := i18n.T(l, "assistant-reports.verdict_"+outcome)
	if reason == "" {
		return label
	}
	return i18n.T(l, "assistant-reports.verdict_line", i18n.Args{"verdict": label, "reason": reason})
}

// FitDecisionVerdict fits a decision's verdict line into the first screen (HeadlineMaxRunes plus the label's margin).
// A headline that does not fit is cut at a safe point and what was cut leads the folded detail, which is returned.
func FitDecisionVerdict(l i18n.Lang, headline, detail string) (line, folded string) {
	const decide = "decide"
	line = VerdictLine(l, decide, headline)
	budget := HeadlineMaxRunes + CardVerdictPrefixMargin
	if utf8.RuneCountInString(line) <= budget {
		return line, detail
	}
	overhead := utf8.RuneCountInString(VerdictLine(l, decide, "x")) - 1
	short, rest := Split(headline, max(20, budget-overhead))
	if rest != "" {
		detail = AppendDetail(rest, detail)
	}
	return VerdictLine(l, decide, short), detail
}

// FitRecommend fits a recommend line into its first-screen budget. cut is the whole line when it had to be shortened,
// for the folded details to carry.
func FitRecommend(recommend string) (line, cut string) {
	if utf8.RuneCountInString(recommend) <= CardRecommendMaxRunes {
		return recommend, ""
	}
	return ClipWordSafe(recommend, CardRecommendMaxRunes), recommend
}

// FitMeta keeps, in order, the lines that fit the first screen's meta budget (the " · " between two counts), escaped
// for the card. shown says of each line whether it was kept; an empty line never is, and a line that does not fit
// leaves the budget to the shorter ones after it.
func FitMeta(lines ...string) (meta []string, shown []bool) {
	left := CardMetaMaxRunes
	shown = make([]bool, len(lines))
	for i, line := range lines {
		if line == "" {
			continue
		}
		need := utf8.RuneCountInString(line)
		if len(meta) > 0 {
			need += 3 // " · "
		}
		if need <= left {
			meta = append(meta, botcard.EscapeMarkdown(line))
			left -= need
			shown[i] = true
		}
	}
	return meta, shown
}

// Details is what a decision card folds under its first screen besides its follow-ups. An empty field has no section.
type Details struct {
	Evidence   string                             // the evidence detail, in the Agent's markdown
	Recommend  string                             // the recommend line, when the first screen cut it
	Options    []assistantwire.TodoDecisionOption // every option, when the first screen cut any
	LeadsFull  []string                           // the options' full consequences (FullOptionLeadsToSlice)
	Cost       string                             // the cost of waiting, when the first screen has no room for all of it
	Background string                             // where the task came from and how it stands
}

// Sections renders d in the card's order: evidence, recommend, options, cost, background. Evidence keeps its markdown
// with every fence closed; the rest is escaped.
func (d Details) Sections(l i18n.Lang) []string {
	var out []string
	if d.Evidence != "" {
		out = append(out, CloseOpenMarkdown(botcard.CardMarkdown(CloseOpenMarkdown(d.Evidence))))
	}
	if d.Recommend != "" {
		out = append(out, botcard.EscapeMarkdown(d.Recommend))
	}
	if len(d.Options) > 0 {
		lines := make([]string, 0, len(d.Options))
		for i, o := range d.Options {
			line := i18n.T(l, "assistant-reports.decision_option_short", i18n.Args{"n": i + 1, "label": o.Label})
			if leads := FullOptionLeadsToSlice(d.Options, d.LeadsFull, i); leads != "" {
				line = i18n.T(l, "assistant-reports.decision_option", i18n.Args{"n": i + 1, "label": o.Label, "leads_to": leads})
			}
			lines = append(lines, botcard.EscapeMarkdown(line))
		}
		out = append(out, i18n.T(l, "assistant-reports.decision_detail_options_heading")+"\n"+strings.Join(lines, "\n"))
	}
	if d.Cost != "" {
		out = append(out, botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.decision_cost", i18n.Args{"cost": d.Cost})))
	}
	if d.Background != "" {
		out = append(out, i18n.T(l, "assistant-reports.decision_detail_context_heading")+"\n"+botcard.EscapeMarkdown(d.Background))
	}
	return out
}
