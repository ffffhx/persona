package permconfirm

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The report kinds whose latest report an owner's card names: the agent says it is blocked, or it asks something
// (report_to_supervisor's kinds, agent_control.go).
const (
	agentReportBlocked  = "blocked"
	agentReportQuestion = "question"
)

// agentReportLineMax is how many runes of the agent's one-line report an owner's card quotes.
const agentReportLineMax = 120

// AgentReportDue reports whether a task's latest agent report, of kind and said at at, belongs on the owner's card
// asked at askedAt: the agent said it is blocked or asked something, and no earlier review came after the report.
// reviews are the task's review times in any order; the review that raises the card itself (one at or after askedAt)
// does not count, because a report it read is exactly what the card should name. A zero at is no report.
func AgentReportDue(kind string, at time.Time, reviews []time.Time, askedAt time.Time) bool {
	if kind != agentReportBlocked && kind != agentReportQuestion || at.IsZero() {
		return false
	}
	for _, reviewed := range reviews {
		if !askedAt.IsZero() && !reviewed.Before(askedAt) {
			continue
		}
		if !reviewed.Before(at) {
			return false
		}
	}
	return true
}

// LatestAgentReport is what an owner's card asked at askedAt names of its task's latest agent report: the report's
// kind, the one line the card quotes and when it was said, when the report belongs on the card (AgentReportDue), and
// zero values when it does not. line is the report as the supervisor paraphrased it and text the agent's own words,
// quoted when there is no paraphrase; oneLine folds what is quoted into a single line. The task's reviews are given
// by their number and the time of each. The card never carries the report's detail, which no one has checked.
func LatestAgentReport(kind, line, text string, at time.Time, reviews int, reviewedAt func(i int) time.Time, askedAt time.Time, oneLine func(string) string) (string, string, time.Time) {
	times := make([]time.Time, 0, reviews)
	for i := range reviews {
		times = append(times, reviewedAt(i))
	}
	if !AgentReportDue(kind, at, times, askedAt) {
		return "", "", time.Time{}
	}
	return kind, oneLine(cmp.Or(line, text)), at
}

// AgentReportLine renders the one line an owner's card adds about its task's latest blocked or question report: its
// kind, when it was said, the agent's own single line, and where the full report is. The line is the agent's claim,
// not a checked fact, so the card quotes one clipped line and points to the task's details instead of carrying the
// report. "" for another kind or an empty line.
func AgentReportLine(l i18n.Lang, loc *time.Location, kind, line string, at time.Time, clip func(string, int) string) string {
	key := ""
	switch kind {
	case agentReportBlocked:
		key = "assistant-reports.decision_agent_report_blocked"
	case agentReportQuestion:
		key = "assistant-reports.decision_agent_report_question"
	}
	if line = clip(line, agentReportLineMax); key == "" || line == "" {
		return ""
	}
	if loc == nil {
		loc = time.UTC
	}
	return i18n.T(l, key, i18n.Args{"time": at.In(loc).Format("01-02 15:04"), "line": line})
}

// WithAgentReportLine appends the agent report line to a card's existing background or question body; either may be
// "".
func WithAgentReportLine(existing, line, sep string) string {
	switch {
	case line == "":
		return existing
	case existing == "":
		return line
	}
	return existing + sep + line
}

// BackgroundWithAgentReport is a decision card's background (DecisionBackgroundText) with the agent report line
// (AgentReportLine) after it on the same line; the background alone when no report is named.
func BackgroundWithAgentReport(l i18n.Lang, loc *time.Location, background, kind, line string, at time.Time, clip func(string, int) string) string {
	return WithAgentReportLine(background, AgentReportLine(l, loc, kind, line, at, clip), " · ")
}

// QuestionWithAgentReport is an owner's question body with the agent report line under it as a paragraph of its own;
// the body alone when no report is named.
func QuestionWithAgentReport(l i18n.Lang, loc *time.Location, body, kind, line string, at time.Time, clip func(string, int) string) string {
	return WithAgentReportLine(body, AgentReportLine(l, loc, kind, line, at, clip), "\n\n")
}
