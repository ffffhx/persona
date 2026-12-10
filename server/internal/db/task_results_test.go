package db

import (
	"sync"
	"testing"
	"time"
)

func TestTaskResultReads(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, id := range []string{"X", "Y"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(key, session string, when time.Time) {
		t.Helper()
		if err := d.PublishTaskResult(ctx, "X", at, key, when, TaskResult{Machine: "M", Session: session, Item: key, Text: key}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() map[string]TaskResult {
		t.Helper()
		rows, err := d.CurrentTaskResults(ctx, []string{"X"})
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]TaskResult{}
		for _, r := range rows["X"] {
			result[r.Item] = r
		}
		return result
	}
	publish("A1", "A", at)
	publish("B1", "B", at)
	a, b := list()["A1"], list()["B1"]
	if a.ID == "" || b.ID == "" || a.ID == b.ID || a.Legacy || a.Seen || b.Seen {
		t.Fatalf("published: %#v", list())
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if ok, err := d.ReadTaskResult(ctx, "X", a.ID); err != nil || !ok {
				t.Errorf("read: %v %v", ok, err)
			}
		})
	}
	wg.Wait()
	if ok, err := d.ReadTaskResult(ctx, "Y", b.ID); ok || err != nil {
		t.Fatalf("foreign read: %v %v", ok, err)
	}
	publish("A1", "A", at)
	if r := list(); len(r) != 2 || r["A1"].ID != a.ID || !r["A1"].Seen || r["B1"].Seen {
		t.Fatalf("replay: %#v", r)
	}
	publish("A2", "A", at.Add(time.Millisecond))
	if ok, err := d.ReadTaskResult(ctx, "X", a.ID); err != nil || !ok {
		t.Fatalf("old read: %v %v", ok, err)
	}
	if r := list(); len(r) != 2 || r["A2"].Seen || r["B1"].Seen {
		t.Fatalf("new round: %#v", r)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET done_at=now(),done_by='auto',done_reason='finished' WHERE id='X'`); err != nil {
		t.Fatal(err)
	}
	if r := list()[""]; r.ID == "" || r.Seen || r.Text != "finished" {
		t.Fatalf("close: %#v", r)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET reopened_at=now(),done_at=NULL,done_by='' WHERE id='X'`); err != nil {
		t.Fatal(err)
	}
	if r := list(); len(r) != 0 {
		t.Fatalf("old epoch: %#v", r)
	}
}

func TestTaskResultMigration(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Recreate the pre-upgrade schema in this isolated transaction.
	_, err = tx.Exec(ctx, `DROP TRIGGER task_result_on_report ON todo_decisions;
		DROP FUNCTION task_result_report();
		DROP TRIGGER task_result_on_feed ON assistant_feed;
		DROP TRIGGER task_result_on_setting ON settings;
		DROP TRIGGER task_result_on_close ON todos;
		DROP FUNCTION task_result_feed(), task_result_setting_trigger(), task_result_setting(text,jsonb,jsonb,boolean), task_result_close();
		DROP TABLE task_result_reads,task_results;
		INSERT INTO todos(id,title,created_at,updated_at,done_at,seen_at,done_by) VALUES
		('old','old answer',now()-interval '1 day',now(),now(),now(),'auto'),
		('manual','manual close',now()-interval '1 day',now(),now(),now(),'');
		INSERT INTO settings(key,value) VALUES ('assistant.acceptance',
		jsonb_build_object('old',jsonb_build_object('outcome','done','asked_at',now(),'reason','old delivery')))`)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := migrations.ReadFile("migrations/manager/20261128080000_task_result_reads.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := tx.QueryRow(ctx, `SELECT body FROM task_results WHERE todo_id='old' AND source='close'`).Scan(&body); err != nil || body != "" {
		t.Fatalf("old close without conclusion: %q %v", body, err)
	}
	var legacy, reads, manual int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM task_results WHERE todo_id='old' AND legacy),
		(SELECT count(*) FROM task_result_reads), (SELECT count(*) FROM task_results WHERE todo_id='manual')`).Scan(&legacy, &reads, &manual); err != nil || legacy != 2 || reads != 0 || manual != 0 {
		t.Fatalf("backfill legacy=%d, reads=%d, manual=%d: %v", legacy, reads, manual, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES ('assistant.todo_stages',
		jsonb_build_object('old',jsonb_build_object('check',jsonb_build_object('verdict','done','at',now(),'work_since',now(),'reason','check verdict'))));
		UPDATE settings SET value=jsonb_set(value,'{old,stage}','"verify"') WHERE key='assistant.todo_stages'`); err != nil {
		t.Fatal(err)
	}
	var found int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_results WHERE todo_id='old' AND body='check verdict' AND NOT legacy`).Scan(&found); err != nil || found != 1 {
		t.Fatalf("repeated setting publication: %d %v", found, err)
	}
}

func TestTaskResultSecondFormalReport(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "C", Title: "Concern", Kind: KindConcern, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	report := func(id, body string, when time.Time) []TaskResult {
		t.Helper()
		_, _, err := d.ReportConcern(ctx, TodoDecisionRow{ID: id, TodoID: "C", Source: DecisionReported, Choice: body, SourceMachine: "M", SourceSession: "same", CreatedAt: when}, body)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := d.CurrentTaskResults(ctx, []string{"C"})
		if err != nil {
			t.Fatal(err)
		}
		return rows["C"]
	}
	a := report("d1", "first report", at)
	if len(a) != 1 || a[0].Text != "first report" {
		t.Fatal(a)
	}
	if ok, err := d.ReadTaskResult(ctx, "C", a[0].ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b := report("d2", "second report", at.Add(time.Millisecond))
	if len(b) != 2 || b[0].ID != a[0].ID || !b[0].Seen || b[1].ID == a[0].ID || b[1].Seen || b[1].Text != "second report" {
		t.Fatal(b)
	}
}

func TestTaskResultEmptyCloseAndAskRounds(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	epoch := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "X", Title: "title only", CreatedAt: epoch, UpdatedAt: epoch}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET done_at=now(),done_by='review' WHERE id='X'`); err != nil {
		t.Fatal(err)
	}
	rows, err := d.CurrentTaskResults(ctx, []string{"X"})
	if err != nil || len(rows["X"]) != 1 {
		t.Fatal(rows, err)
	}
	empty := rows["X"][0]
	if empty.Text != "" || !empty.Legacy {
		t.Fatal(empty)
	}
	if ok, err := d.ReadTaskResult(ctx, "X", empty.ID); err != nil || ok {
		t.Fatalf("empty body confirmed: %t %v", ok, err)
	}
	for i := range 2 {
		when := epoch.Add(time.Duration(i+1) * time.Millisecond).Format(time.RFC3339Nano)
		if err := d.PutSetting(ctx, "assistant.acceptance", map[string]any{"X": map[string]any{"outcome": "done", "asked_at": when, "reason": "repeat wording"}}); err != nil {
			t.Fatal(err)
		}
		rows, err = d.CurrentTaskResults(ctx, []string{"X"})
		if err != nil || len(rows["X"]) != i+2 {
			t.Fatal(rows, err)
		}
		var matched int
		for _, r := range rows["X"] {
			if r.AskRound == when && r.Text == "repeat wording" && !r.Seen {
				if ok, err := d.ReadTaskResult(ctx, "X", r.ID); err != nil || !ok {
					t.Fatal(ok, err)
				}
				matched++
			}
		}
		if matched != 1 {
			t.Fatalf("round %s: %+v", when, rows)
		}
	}
}

func TestReadAcceptanceHistoryOnlyMarksExactResult(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	epoch := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"x", "y"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: epoch, UpdatedAt: epoch}); err != nil {
			t.Fatal(err)
		}
	}
	book := map[string]map[string]string{}
	round := epoch.Add(time.Minute).Format(time.RFC3339Nano)
	for _, id := range []string{"x", "y"} {
		book[id] = map[string]string{"asked_at": round, "reason": "same words", "outcome": "done"}
	}
	if err := d.PutSetting(ctx, "assistant.acceptance", book); err != nil {
		t.Fatal(err)
	}
	newRound := epoch.Add(time.Hour).Format(time.RFC3339Nano)
	book["x"]["asked_at"] = newRound
	if err := d.PutSetting(ctx, "assistant.acceptance", book); err != nil {
		t.Fatal(err)
	}
	book["x"]["history_read_at"] = newRound
	// A failure in the second write must roll back the first as well.
	if _, err := d.pool.Exec(ctx, `ALTER TABLE task_result_reads ADD CONSTRAINT deny_history_fixture CHECK (todo_id <> 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := d.ReadAcceptanceHistory(ctx, book, map[string]string{"x": newRound}); err == nil {
		t.Fatal("injected read failure succeeded")
	}
	var stored map[string]map[string]string
	if _, err := d.Setting(ctx, "assistant.acceptance", &stored); err != nil || stored["x"]["history_read_at"] != "" {
		t.Fatalf("partial read marker: %v %v", stored, err)
	}
	if _, err := d.pool.Exec(ctx, `ALTER TABLE task_result_reads DROP CONSTRAINT deny_history_fixture`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.ReadAcceptanceHistory(ctx, book, map[string]string{"x": newRound}); err != nil {
			t.Fatal(err)
		}
	}
	observed, err := d.CurrentTaskResults(ctx, []string{"x", "y"})
	if err != nil || len(observed["x"]) != 2 || len(observed["y"]) != 1 {
		t.Fatal(observed, err)
	}
	for id, rs := range observed {
		for _, r := range rs {
			if r.Seen != (id == "x" && r.AskRound == newRound) {
				t.Fatalf("unexpected read: %s %+v", id, r)
			}
		}
	}
}
