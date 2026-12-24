package permconfirm_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestAgentReportDue(t *testing.T) {
	reported := time.Date(2026, 12, 24, 10, 30, 0, 0, time.UTC)
	asked := reported.Add(10 * time.Minute)
	for _, tc := range []struct {
		name    string
		kind    string
		at      time.Time
		reviews []time.Time
		asked   time.Time
		want    bool
	}{
		{"blocked with no review", "blocked", reported, nil, asked, true},
		{"question with no review", "question", reported, nil, asked, true},
		{"progress is not named", "progress", reported, nil, asked, false},
		{"done is not named", "done", reported, nil, asked, false},
		{"unknown kind is not named", "", reported, nil, asked, false},
		{"no report time", "blocked", time.Time{}, nil, asked, false},
		{"reported after the last earlier review", "blocked", reported, []time.Time{reported.Add(-time.Hour)}, asked, true},
		{"an earlier review came after the report", "blocked", reported, []time.Time{reported.Add(time.Minute)}, asked, false},
		{"an earlier review at the report's own time", "blocked", reported, []time.Time{reported}, asked, false},
		{"the review raising the card does not count", "blocked", reported, []time.Time{reported.Add(-time.Hour), asked}, asked, true},
		{"a review after the card was asked does not count", "question", reported, []time.Time{asked.Add(time.Minute)}, asked, true},
		{"reviews in any order", "blocked", reported, []time.Time{reported.Add(time.Minute), reported.Add(-time.Hour)}, asked, false},
		{"no asked time counts every review", "blocked", reported, []time.Time{reported.Add(time.Minute)}, time.Time{}, false},
	} {
		if got := permconfirm.AgentReportDue(tc.kind, tc.at, tc.reviews, tc.asked); got != tc.want {
			t.Errorf("%s: AgentReportDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAgentReportLine(t *testing.T) {
	at := time.Date(2026, 12, 24, 2, 30, 0, 0, time.UTC)
	shanghai := time.FixedZone("UTC+8", 8*60*60)
	clip := func(s string, n int) string {
		if r := []rune(s); len(r) > n {
			return string(r[:n]) + "…"
		}
		return s
	}
	for _, tc := range []struct {
		lang i18n.Lang
		kind string
		want string
	}{
		{i18n.En, "blocked", "Agent's latest report (blocked, 12-24 10:30): needs the owner to ask the vendor (full report in the task's details, under Latest report)"},
		{i18n.En, "question", "Agent's latest report (asking, 12-24 10:30): needs the owner to ask the vendor (full report in the task's details, under Latest report)"},
		{i18n.ZhHans, "blocked", "Agent 最新汇报（受阻，12-24 10:30）：needs the owner to ask the vendor（原文见任务详情的“最新汇报”）"},
		{i18n.ZhHans, "question", "Agent 最新汇报（提问，12-24 10:30）：needs the owner to ask the vendor（原文见任务详情的“最新汇报”）"},
		{i18n.Ja, "blocked", "Agent の最新報告（ブロック中、12-24 10:30）：needs the owner to ask the vendor（原文はタスク詳細の「最新の報告」）"},
		{i18n.Ja, "question", "Agent の最新報告（質問、12-24 10:30）：needs the owner to ask the vendor（原文はタスク詳細の「最新の報告」）"},
	} {
		if got := permconfirm.AgentReportLine(tc.lang, shanghai, tc.kind, "needs the owner to ask the vendor", at, clip); got != tc.want {
			t.Errorf("%s %s: AgentReportLine = %q, want %q", tc.lang, tc.kind, got, tc.want)
		}
	}
	for _, kind := range []string{"progress", "done", ""} {
		if got := permconfirm.AgentReportLine(i18n.En, shanghai, kind, "line", at, clip); got != "" {
			t.Errorf("kind %q: AgentReportLine = %q, want none", kind, got)
		}
	}
	if got := permconfirm.AgentReportLine(i18n.En, shanghai, "blocked", "", at, clip); got != "" {
		t.Errorf("empty line: AgentReportLine = %q, want none", got)
	}
	// A nil location reads as UTC, and the quoted line is clipped: the card carries one line, never the report.
	long := strings.Repeat("x", 500)
	got := permconfirm.AgentReportLine(i18n.En, nil, "blocked", long, at, clip)
	if !strings.Contains(got, "12-24 02:30") {
		t.Errorf("nil location: AgentReportLine = %q, want the UTC time", got)
	}
	if strings.Contains(got, strings.Repeat("x", 121)) || !strings.Contains(got, strings.Repeat("x", 120)+"…") {
		t.Errorf("long line: AgentReportLine = %q, want 120 runes of the line", got)
	}
}

func TestWithAgentReportLine(t *testing.T) {
	for _, tc := range []struct{ existing, line, sep, want string }{
		{"From the main conversation", "Agent's latest report", " · ", "From the main conversation · Agent's latest report"},
		{"", "Agent's latest report", " · ", "Agent's latest report"},
		{"Body", "", "\n\n", "Body"},
		{"Body", "Agent's latest report", "\n\n", "Body\n\nAgent's latest report"},
		{"", "", "\n\n", ""},
	} {
		if got := permconfirm.WithAgentReportLine(tc.existing, tc.line, tc.sep); got != tc.want {
			t.Errorf("WithAgentReportLine(%q, %q) = %q, want %q", tc.existing, tc.line, got, tc.want)
		}
	}
}
