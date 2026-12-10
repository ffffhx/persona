package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskResult carries the immutable rendered item identity even after its agent is released.
type TaskResult struct {
	AskRound string `json:"ask_round,omitempty"`
	ID       string `json:"id"`
	Text     string `json:"text"`
	Machine  string `json:"machine_id,omitempty"`
	Session  string `json:"session_id,omitempty"`
	Item     string `json:"item_id,omitempty"`
	Legacy   bool   `json:"legacy,omitempty"`
	Seen     bool   `json:"seen,omitempty"`
}

func (d *DB) PublishTaskResult(ctx context.Context, todo string, epoch time.Time, source string, at time.Time, r TaskResult) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO task_results(todo_id,epoch,source,machine_id,session_id,item_id,body,published_at,legacy)
		SELECT id,coalesce(reopened_at,created_at),$3,$4,$5,$6,$7,$8,
			$8 < (SELECT applied_at FROM schema_migrations WHERE part='manager' AND version=20261128080000)
		FROM todos WHERE id=$1 AND coalesce(reopened_at,created_at)=$2
		ON CONFLICT(todo_id,epoch,source) DO UPDATE SET item_id=excluded.item_id,body=excluded.body
		WHERE task_results.item_id='' AND excluded.item_id<>''`, todo, epoch, source, r.Machine, r.Session, r.Item, r.Text, at)
	return err
}

func (d *DB) CurrentTaskResults(ctx context.Context, ids []string) (map[string][]TaskResult, error) {
	// A new final answer in one conversation replaces its own previous answer.
	// Reading in another conversation never advances a shared cursor.
	rows, err := d.pool.Query(ctx, `SELECT todo_id,id,body,machine_id,session_id,item_id,legacy,seen,ask_round FROM (
		SELECT DISTINCT ON (r.todo_id, r.machine_id, r.session_id, CASE WHEN r.session_id='' OR r.source LIKE 'report:%' THEN r.source ELSE '' END)
			r.todo_id,r.id::text,r.body,r.machine_id,r.session_id,r.item_id,r.legacy,a.result_id IS NOT NULL AS seen,r.published_at,r.ask_round
		FROM task_results r JOIN todos t ON t.id=r.todo_id
		LEFT JOIN task_result_reads a ON a.todo_id=r.todo_id AND a.result_id=r.id
		WHERE r.todo_id=ANY($1) AND r.epoch=coalesce(t.reopened_at,t.created_at)
		ORDER BY r.todo_id,r.machine_id,r.session_id,CASE WHEN r.session_id='' OR r.source LIKE 'report:%' THEN r.source ELSE '' END,r.published_at DESC,r.id DESC
	) current ORDER BY todo_id,published_at,id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]TaskResult{}
	for rows.Next() {
		var todo string
		var r TaskResult
		if err := rows.Scan(&todo, &r.ID, &r.Text, &r.Machine, &r.Session, &r.Item, &r.Legacy, &r.Seen, &r.AskRound); err != nil {
			return nil, err
		}
		out[todo] = append(out[todo], r)
	}
	return out, rows.Err()
}

func (d *DB) ReadTaskResult(ctx context.Context, todo, id string) (bool, error) {
	// One statement also handles two devices acknowledging the same result.
	var found bool
	err := d.pool.QueryRow(ctx, `WITH target AS (SELECT todo_id,id FROM task_results WHERE todo_id=$1 AND id::text=$2 AND trim(body)<>''),
		receipt AS (INSERT INTO task_result_reads(todo_id,result_id) SELECT * FROM target ON CONFLICT DO NOTHING)
		SELECT EXISTS(SELECT FROM target)`, todo, id).Scan(&found)
	return found, err
}

// ReadAcceptanceHistory commits the notification's read marker and the exact
// round's task-detail receipt together. Other results on that task stay unread.
func (d *DB) ReadAcceptanceHistory(ctx context.Context, book any, rounds map[string]string) error {
	if d.sets == HubSet {
		return errors.New("acceptance history requires manager storage")
	}
	raw, err := json.Marshal(book)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		// A nonempty history batch always operates on an existing manager book.
		tag, err := tx.Exec(ctx, `UPDATE settings SET value=$1,updated_at=now() WHERE key='assistant.acceptance'`, raw)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("acceptance book missing")
		}
		_, err = tx.Exec(ctx, `INSERT INTO task_result_reads(todo_id,result_id)
			SELECT r.todo_id,r.id FROM jsonb_each_text($1::jsonb) picked
			JOIN task_results r ON r.todo_id=picked.key AND r.ask_round=picked.value
			JOIN todos t ON t.id=r.todo_id AND r.epoch=coalesce(t.reopened_at,t.created_at)
			WHERE trim(r.body)<>'' ON CONFLICT DO NOTHING`, rounds)
		return err
	})
}
