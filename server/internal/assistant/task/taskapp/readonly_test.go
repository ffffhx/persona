package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestReadonlyReuseNeedsExplicitScopeChange(t *testing.T) {
	writable := "acceptEdits"
	for _, tc := range []struct {
		name, why, capability string
		mode                  *string
		approval              bool
	}{
		{name: "omitted readonly and permission", why: "continue the work"},
		{name: "reuse without continuation", mode: &writable},
		{name: "generated continuation reason", why: "continuation", mode: &writable},
		{name: "explicit continuation", why: "implement the diagnosed fix", mode: &writable, approval: true},
		{name: "explicit capability", why: "implement the diagnosed fix", capability: "workspace", approval: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval, err := CheckReadonlyReuse("todo_example", tc.why, tc.mode, tc.capability)
			if approval != tc.approval || tc.approval && err != nil || !tc.approval && (err == nil || !strings.Contains(err.Error(), "todo_example")) {
				t.Fatalf("approval = %v, error = %v", approval, err)
			}
		})
	}
}

func TestOwnerReadonlyApproval(t *testing.T) {
	at := time.Now().UTC()
	scoped := db.TodoDecisionRow{Source: db.DecisionCard, CreatedAt: at.Add(time.Minute), ExecutionMode: "default"}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{scoped}, at); ok {
		t.Fatal("a scoped permission cannot authorize an unrelated writable assignment")
	}
	for _, tc := range []struct {
		name           string
		source         string
		question       string
		choice, reason string
		at             time.Time
		want           bool
	}{
		{name: "writable option", source: db.DecisionManual, choice: "Approve and use a writable Agent", at: at.Add(time.Minute), want: true},
		{name: "implementation words", source: db.DecisionThread, choice: "Investigation done", reason: "直接修复并提交", at: at.Add(time.Minute), want: true},
		{name: "card yes to writable scope", source: db.DecisionCard, question: "Allow a writable implementation Agent?", choice: "Yes", at: at.Add(time.Minute), want: true},
		{name: "agent note", source: db.DecisionAgent, choice: "Use writable permissions", at: at.Add(time.Minute)},
		{name: "outcome", source: db.DecisionOutcome, choice: "Approved writable implementation", at: at.Add(time.Minute)},
		{name: "any current effective owner decision", source: db.DecisionManual, question: "Which region?", choice: "Production", at: at.Add(time.Minute), want: true},
		{name: "owner keeps readonly still records an owner decision", source: db.DecisionManual, choice: "Keep investigating", reason: "Do not edit yet", at: at.Add(time.Minute), want: true},
		{name: "before start", source: db.DecisionManual, choice: "Approve writable implementation", at: at.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := tc.at
			if created.IsZero() {
				created = at
			}
			_, got := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: tc.source, Question: tc.question, Choice: tc.choice,
				Reason: tc.reason, CreatedAt: created}}, at)
			if got != tc.want {
				t.Fatalf("approved = %v, want %v", got, tc.want)
			}
		})
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Approve writable Agent",
		CreatedAt: at.Add(time.Minute)}}, time.Time{}); ok {
		t.Fatal("legacy read-only start without a timestamp must fail closed")
	}

	// Explicit non-grant choice on an execution-offer decision card must block same-machine
	// fallback and clear any earlier unscoped owner engagement until a newer approval arrives.
	declined := db.TodoDecisionRow{Source: db.DecisionCard, Choice: "Keep read-only", CreatedAt: at.Add(2 * time.Minute), ExecutionOfferDenied: true}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{declined}, at); ok {
		t.Fatal("explicit Keep read-only choice on execution-offer card authorized writable takeover")
	}
	if !OwnerReadonlyDeclined([]db.TodoDecisionRow{declined}, at) {
		t.Fatal("OwnerReadonlyDeclined did not report explicit execution-offer refusal")
	}
	earlier := db.TodoDecisionRow{Source: db.DecisionManual, Question: "Which branch?", Choice: "main", CreatedAt: at.Add(time.Minute)}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{earlier, declined}, at); ok {
		t.Fatal("earlier ordinary decision survived a later explicit Keep read-only card refusal")
	}
	if !OwnerReadonlyDeclined([]db.TodoDecisionRow{earlier, declined}, at) {
		t.Fatal("OwnerReadonlyDeclined missed refusal after earlier ordinary decision")
	}
	laterApproval := db.TodoDecisionRow{Source: db.DecisionManual, Choice: "Proceed with writable fix", CreatedAt: at.Add(3 * time.Minute)}
	if gotAt, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{earlier, declined, laterApproval}, at); !ok || !gotAt.Equal(laterApproval.CreatedAt) {
		t.Fatalf("fresh owner approval after refusal was blocked: at=%v ok=%v", gotAt, ok)
	}
	if OwnerReadonlyDeclined([]db.TodoDecisionRow{earlier, declined, laterApproval}, at) {
		t.Fatal("fresh owner approval after refusal did not clear declined flag")
	}
}

func TestOwnerReadonlyApprovalMultiQuestionCardOrder(t *testing.T) {
	at := time.Now().UTC()
	earlier := db.TodoDecisionRow{
		ID: "dec_earlier", Source: db.DecisionManual, Question: "Which branch?", Choice: "main",
		CreatedAt: at.Add(time.Minute),
	}
	cardTime := at.Add(2 * time.Minute)
	keepReadonly := func(ts time.Time) db.TodoDecisionRow {
		return db.TodoDecisionRow{
			ID: "dec_q_exec", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "agent01",
			SourceMessage: "ix_multi_card", Question: "Allow writable continuation?", Choice: "Keep read-only",
			ExecutionOfferDenied: true, CreatedAt: ts,
		}
	}
	markdown := func(ts time.Time) db.TodoDecisionRow {
		return db.TodoDecisionRow{
			ID: "dec_q_fmt", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "agent01",
			SourceMessage: "ix_multi_card", Question: "Report format?", Choice: "Markdown",
			CreatedAt: ts,
		}
	}

	t.Run("forward_keep_readonly_then_markdown", func(t *testing.T) {
		rows := []db.TodoDecisionRow{
			earlier,
			keepReadonly(cardTime),
			markdown(cardTime.Add(time.Microsecond)),
		}
		if gotAt, ok := OwnerReadonlyApproval(rows, at); ok {
			t.Fatalf("same-card ordinary answer restored approval after Keep read-only: at=%v", gotAt)
		}
		if !OwnerReadonlyDeclined(rows, at) {
			t.Fatal("same-card ordinary answer cleared ExecutionOfferDenied refusal")
		}
	})

	t.Run("reverse_markdown_then_keep_readonly", func(t *testing.T) {
		rows := []db.TodoDecisionRow{
			earlier,
			markdown(cardTime),
			keepReadonly(cardTime.Add(time.Microsecond)),
		}
		if gotAt, ok := OwnerReadonlyApproval(rows, at); ok {
			t.Fatalf("reverse-order Keep read-only card authorized writable takeover: at=%v", gotAt)
		}
		if !OwnerReadonlyDeclined(rows, at) {
			t.Fatal("reverse-order Keep read-only card did not report refusal")
		}
	})

	t.Run("ordinary_multi_question_card_without_execution_offer", func(t *testing.T) {
		rows := []db.TodoDecisionRow{
			{
				ID: "dec_plain_1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "agent01",
				SourceMessage: "ix_plain_card", Question: "Which branch?", Choice: "main",
				CreatedAt: cardTime,
			},
			{
				ID: "dec_plain_2", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "agent01",
				SourceMessage: "ix_plain_card", Question: "Report format?", Choice: "Markdown",
				CreatedAt: cardTime.Add(time.Microsecond),
			},
		}
		if gotAt, ok := OwnerReadonlyApproval(rows, at); !ok || !gotAt.Equal(cardTime.Add(time.Microsecond)) {
			t.Fatalf("ordinary multi-question card approval = (%v, %v), want (%v, true)", gotAt, ok, cardTime.Add(time.Microsecond))
		}
		if OwnerReadonlyDeclined(rows, at) {
			t.Fatal("ordinary multi-question card unexpectedly marked declined")
		}
	})

	t.Run("later_card_after_forward_order_decline_restores_approval", func(t *testing.T) {
		laterCard := db.TodoDecisionRow{
			ID: "dec_later_card", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "agent01",
			SourceMessage: "ix_followup_card", Question: "Proceed now?", Choice: "Yes, implement fix",
			CreatedAt: at.Add(3 * time.Minute),
		}
		rows := []db.TodoDecisionRow{
			earlier,
			keepReadonly(cardTime),
			markdown(cardTime.Add(time.Microsecond)),
			laterCard,
		}
		if gotAt, ok := OwnerReadonlyApproval(rows, at); !ok || !gotAt.Equal(laterCard.CreatedAt) {
			t.Fatalf("later card approval after decline = (%v, %v), want (%v, true)", gotAt, ok, laterCard.CreatedAt)
		}
		if OwnerReadonlyDeclined(rows, at) {
			t.Fatal("later card approval after decline did not clear declined flag")
		}
	})
}

func TestPersistedReadonlyTaskModes(t *testing.T) {
	if !IsReadonlyTask(true, "bypassPermissions", "") || !IsReadonlyTask(false, "plan", "") || !IsReadonlyTask(false, "", "readonly") ||
		IsReadonlyTask(false, "default", "workspace") {
		t.Fatal("persisted read-only task markers were interpreted incorrectly")
	}
}

func TestReadonlyPermissionKeepsExplicitPlan(t *testing.T) {
	plan, defaultMode := "plan", "default"
	if ReadonlyPermission(true, &plan) != "plan" || ReadonlyPermission(true, &defaultMode) != "default" ||
		ReadonlyPermission(true, nil) != "default" || ReadonlyPermission(false, nil) != "plan" {
		t.Fatal("read-only permission did not retain the requested sandbox")
	}
}

func TestAdvanceReadonlyFallbackIgnoresAnswerResume(t *testing.T) {
	start := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	approved := start.Add(10 * time.Minute)
	resumed := approved.Add(time.Second)

	var got, resume time.Time
	got, resume = AdvanceReadonlyFallback(got, resume, "role_pipeline", start)
	got, resume = AdvanceReadonlyFallback(got, resume, "answer_resume", resumed)
	got = ResolveReadonlyFallback(got, resume)
	if !got.Equal(start) {
		t.Fatalf("readonly fallback = %v, want %v (answer_resume must not advance readonlyAt)", got, start)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Apply fix", CreatedAt: approved}}, got); !ok {
		t.Fatal("owner decision after original start must approve writable continuation after answer_resume relink")
	}

	var onlyPrimary, onlyResume time.Time
	onlyPrimary, onlyResume = AdvanceReadonlyFallback(onlyPrimary, onlyResume, "answer_resume", resumed)
	onlyGot := ResolveReadonlyFallback(onlyPrimary, onlyResume)
	if !onlyGot.Equal(resumed) {
		t.Fatalf("resume-only readonly fallback = %v, want %v", onlyGot, resumed)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Stale choice", CreatedAt: approved}}, onlyGot); ok {
		t.Fatal("decision before answer_resume lower bound must not approve legacy resume-only task")
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Post-resume approval", CreatedAt: resumed.Add(time.Second)}}, onlyGot); !ok {
		t.Fatal("decision after answer_resume lower bound must approve legacy resume-only task")
	}

	sliceFallback := ReadonlyAgentsFallback(2, func(i int) (string, time.Time) {
		if i == 0 {
			return "role_pipeline", start
		}
		return "answer_resume", resumed
	})
	if !sliceFallback.Equal(start) {
		t.Fatalf("ReadonlyAgentsFallback = %v, want %v", sliceFallback, start)
	}
}
