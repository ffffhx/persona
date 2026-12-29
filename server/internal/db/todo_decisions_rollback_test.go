package db

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeDecisionInsertTx struct {
	pgx.Tx
	insertedCols []string
	insertedArgs []any
	stored       map[string]any
}

var insertColsRe = regexp.MustCompile(`(?is)INSERT\s+INTO\s+todo_decisions\s*\(([^)]+)\)\s*SELECT\s+(.+?)\s+WHERE\b`)

func splitTopLevelCSV(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if start < len(s) {
		parts = append(parts, strings.TrimSpace(s[start:]))
	}
	return parts
}

func (f *fakeDecisionInsertTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "pg_advisory_xact_lock") {
		return pgconn.NewCommandTag("SELECT 1"), nil
	}
	m := insertColsRe.FindStringSubmatch(sql)
	if m == nil {
		return pgconn.CommandTag{}, fmt.Errorf("unexpected SQL: %s", sql)
	}
	cols := splitTopLevelCSV(m[1])
	exprs := splitTopLevelCSV(m[2])
	if len(cols) != len(exprs) {
		return pgconn.CommandTag{}, fmt.Errorf("col/expr count mismatch: %d vs %d", len(cols), len(exprs))
	}
	f.stored = map[string]any{}
	for i := range cols {
		col := cols[i]
		expr := exprs[i]
		f.insertedCols = append(f.insertedCols, col)
		val, err := resolvePlaceholderExpr(expr, args)
		if err != nil {
			return pgconn.CommandTag{}, fmt.Errorf("col %s (%s): %w", col, expr, err)
		}
		f.stored[col] = val
		f.insertedArgs = append(f.insertedArgs, val)
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func resolvePlaceholderExpr(expr string, args []any) (any, error) {
	if strings.HasPrefix(expr, "NULLIF($") {
		idxExpr := strings.TrimPrefix(expr, "NULLIF($")
		idxExpr = strings.SplitN(idxExpr, ",", 2)[0]
		var idx int
		if _, err := fmt.Sscanf(idxExpr, "%d", &idx); err != nil || idx < 1 || idx > len(args) {
			return nil, fmt.Errorf("bad NULLIF placeholder %q", expr)
		}
		return args[idx-1], nil
	}
	if strings.HasPrefix(expr, "$") {
		var idx int
		if _, err := fmt.Sscanf(expr[1:], "%d", &idx); err != nil || idx < 1 || idx > len(args) {
			return nil, fmt.Errorf("bad placeholder %q", expr)
		}
		return args[idx-1], nil
	}
	return nil, fmt.Errorf("unsupported SELECT expression %q", expr)
}

type fakeDecisionRows struct {
	pgx.Rows
	values [][]any
	idx    int
}

func (r *fakeDecisionRows) Next() bool {
	if r.idx >= len(r.values) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeDecisionRows) Scan(dest ...any) error {
	row := r.values[r.idx-1]
	if len(dest) != len(row) {
		return fmt.Errorf("scan dest len %d != row len %d", len(dest), len(row))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = row[i].(string)
		case *bool:
			*d = row[i].(bool)
		case *time.Time:
			*d = row[i].(time.Time)
		case *[]string:
			if v, ok := row[i].([]string); ok {
				*d = append([]string(nil), v...)
			} else {
				*d = nil
			}
		default:
			return fmt.Errorf("unsupported scan dest %T", dest[i])
		}
	}
	return nil
}

func (r *fakeDecisionRows) Close()     {}
func (r *fakeDecisionRows) Err() error { return nil }

type fakeDecisionQuerier struct {
	stored map[string]any
}

var selectColsRe = regexp.MustCompile(`(?is)SELECT\s+(.+?)\s+FROM\s+todo_decisions\s+d\b`)

func (q *fakeDecisionQuerier) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	m := selectColsRe.FindStringSubmatch(sql)
	if m == nil {
		return nil, fmt.Errorf("unexpected SELECT SQL: %s", sql)
	}
	parts := splitTopLevelCSV(m[1])
	row := make([]any, 0, len(parts))
	for _, raw := range parts {
		item := strings.TrimSpace(raw)
		if strings.Contains(strings.ToUpper(item), "SELECT N.ID FROM TODO_DECISIONS") {
			row = append(row, "")
			continue
		}
		if strings.HasPrefix(strings.ToUpper(item), "COALESCE(") {
			inner := item[len("COALESCE("):]
			item = strings.TrimSpace(strings.SplitN(inner, ",", 2)[0])
		}
		item = strings.TrimPrefix(item, "d.")
		val, ok := q.stored[item]
		if !ok {
			// Simulate PostgreSQL column defaults for columns not written by an older binary.
			switch item {
			case "grants_execute", "execution_target_grant", "execution_offer_denied":
				val = false
			case "drops_findings":
				val = []string(nil)
			default:
				val = ""
			}
		}
		row = append(row, val)
	}
	return &fakeDecisionRows{values: [][]any{row}}, nil
}

// forkMainLegacyProjection simulates the exact SELECT projection of fork/main's
// db/todo_decisions.go (which does not read execution_machine or new grant columns).
func forkMainLegacyProjection(stored map[string]any) TodoDecisionRow {
	str := func(k string) string {
		s, _ := stored[k].(string)
		return s
	}
	b := func(k string) bool {
		v, _ := stored[k].(bool)
		return v
	}
	tm, _ := stored["created_at"].(time.Time)
	return TodoDecisionRow{
		ID:                 str("id"),
		TodoID:             str("todo_id"),
		Question:           str("question"),
		Choice:             str("choice"),
		Reason:             str("reason"),
		Source:             str("source"),
		SourceMachine:      str("source_machine"),
		SourceSession:      str("source_session"),
		SourceMessage:      str("source_message"),
		AskID:              str("ask_id"),
		SupersedesID:       str("supersedes_id"),
		CreatedAt:          tm,
		GrantsExecute:      b("grants_execute"),
		ExecutionMode:      str("execution_mode"),
		ExecutionSource:    str("execution_source"),
		ExecutionWorkspace: str("execution_workspace"),
		ExecutionRole:      str("execution_role_id"),
		ExecutionLauncher:  str("execution_launcher"),
		ExecutionHost:      str("execution_host"),
		ExecutionAgent:     str("execution_agent"),
	}
}

// TestCrossMachineGrantRollbackProjectionFailClosed verifies P1 rw-rollback-target:
// a cross-machine execution grant written by the new Hub must NOT look like an active
// grants_execute=true approval on source_machine when read by an older fork/main Hub
// after a rollback, while the new Hub still reads the exact cross-machine grant and
// same-machine / legacy grants remain bidirectionally compatible.
func TestCrossMachineGrantRollbackProjectionFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	t.Run("cross_machine_grant_fails_closed_on_fork_main_rollback", func(t *testing.T) {
		cross := TodoDecisionRow{
			ID:                 "dec_cross",
			TodoID:             "todo_1",
			Question:           "Approve writable execution on machineB?",
			Choice:             "Implement fix on machineB",
			Source:             DecisionCard,
			SourceMachine:      "machineA",
			SourceSession:      "audit-sess-1",
			SourceMessage:      "ask:decision:" + now.Add(-time.Second).Format(time.RFC3339Nano),
			GrantsExecute:      true,
			ExecutionMachine:   "machineB",
			ExecutionMode:      "bypassPermissions",
			ExecutionSource:    "launcher",
			ExecutionLauncher:  "codex",
			ExecutionHost:      "herdr",
			ExecutionAgent:     "codex",
			ExecutionWorkspace: "/code/app",
			CreatedAt:          now,
		}
		tx := &fakeDecisionInsertTx{}
		ok, err := insertDecisionRow(ctx, tx, cross, true)
		if err != nil || !ok {
			t.Fatalf("insertDecisionRow: ok=%v err=%v", ok, err)
		}

		// Old fork/main Hub projection after rollback MUST fail closed:
		// grants_execute=false so FindContinuationDecision rejects it, and execution_mode!=""
		// so OwnerReadonlyApproval skips it — never misattributing machineB approval to machineA.
		oldView := forkMainLegacyProjection(tx.stored)
		if oldView.GrantsExecute {
			t.Fatalf("rollback leak: fork/main legacy projection saw GrantsExecute=true on cross-machine grant (SourceMachine=%q, stored execution_machine=%q)",
				oldView.SourceMachine, tx.stored["execution_machine"])
		}
		if oldView.ExecutionMode != "bypassPermissions" {
			t.Fatalf("fork/main legacy projection lost ExecutionMode = %q, want bypassPermissions (required so OwnerReadonlyApproval skips it)", oldView.ExecutionMode)
		}

		// New Hub reading the exact same stored row MUST recover GrantsExecute=true and ExecutionMachine="machineB".
		newRows, err := listTodoDecisions(ctx, &fakeDecisionQuerier{stored: tx.stored}, "todo_1", false)
		if err != nil || len(newRows) != 1 {
			t.Fatalf("new listTodoDecisions: rows=%+v err=%v", newRows, err)
		}
		if !newRows[0].GrantsExecute || newRows[0].ExecutionMachine != "machineB" || newRows[0].SourceMachine != "machineA" {
			t.Fatalf("new Hub projection mismatch: %+v", newRows[0])
		}
	})

	t.Run("same_machine_grant_stays_compatible_on_both_versions", func(t *testing.T) {
		same := TodoDecisionRow{
			ID:                 "dec_same",
			TodoID:             "todo_1",
			Question:           "Approve writable execution on machineA?",
			Choice:             "Implement fix",
			Source:             DecisionCard,
			SourceMachine:      "machineA",
			SourceSession:      "audit-sess-1",
			SourceMessage:      "ask:decision:" + now.Add(-time.Second).Format(time.RFC3339Nano),
			GrantsExecute:      true,
			ExecutionMachine:   "machineA",
			ExecutionMode:      "default",
			ExecutionSource:    "agent",
			ExecutionLauncher:  "claude",
			ExecutionHost:      "herdr",
			ExecutionAgent:     "claude",
			ExecutionWorkspace: "/code/app",
			CreatedAt:          now,
		}
		tx := &fakeDecisionInsertTx{}
		if ok, err := insertDecisionRow(ctx, tx, same, true); err != nil || !ok {
			t.Fatalf("insertDecisionRow: ok=%v err=%v", ok, err)
		}
		oldView := forkMainLegacyProjection(tx.stored)
		if !oldView.GrantsExecute || oldView.SourceMachine != "machineA" {
			t.Fatalf("same-machine grant broke legacy projection: %+v", oldView)
		}
		newRows, err := listTodoDecisions(ctx, &fakeDecisionQuerier{stored: tx.stored}, "todo_1", false)
		if err != nil || len(newRows) != 1 || !newRows[0].GrantsExecute || newRows[0].ExecutionMachine != "machineA" {
			t.Fatalf("same-machine grant broke new projection: %+v (%v)", newRows, err)
		}
	})

	t.Run("legacy_row_written_by_fork_main_reads_cleanly_on_new_hub", func(t *testing.T) {
		legacyStored := map[string]any{
			"id":                  "dec_legacy",
			"todo_id":             "todo_1",
			"question":            "Approve?",
			"choice":              "Yes",
			"reason":              "",
			"source":              DecisionCard,
			"source_machine":      "machineA",
			"source_session":      "audit-sess-1",
			"source_message":      "ask:decision:" + now.Add(-time.Second).Format(time.RFC3339Nano),
			"ask_id":              "",
			"supersedes_id":       "",
			"created_at":          now,
			"grants_execute":      true,
			"execution_mode":      "default",
			"execution_source":    "agent",
			"execution_workspace": "/code/app",
			"execution_role_id":   "dev",
			"execution_launcher":  "claude",
			"execution_host":      "herdr",
			"execution_agent":     "claude",
		}
		newRows, err := listTodoDecisions(ctx, &fakeDecisionQuerier{stored: legacyStored}, "todo_1", false)
		if err != nil || len(newRows) != 1 || !newRows[0].GrantsExecute || newRows[0].ExecutionMachine != "" || newRows[0].SourceMachine != "machineA" {
			t.Fatalf("legacy row broke new projection: %+v (%v)", newRows, err)
		}
	})
}
