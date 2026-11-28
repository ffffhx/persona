package assistant

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskResultReceiptRouteAndRestart(t *testing.T) {
	d := todoTestDB(t)
	e := newTodoEnv(t, d)
	task := e.create("two final answers")
	other := e.create("different task")
	for _, item := range []string{"A1", "B1"} {
		if err := d.PublishTaskResult(t.Context(), task.ID, task.CreatedAt, item, time.Now(), db.TaskResult{Session: item, Item: item, Text: item}); err != nil {
			t.Fatal(err)
		}
	}
	list := func(e *todoEnv) map[string]db.TaskResult {
		t.Helper()
		var answer todosList
		if err := json.Unmarshal(e.must("GET", "/api/v1/todos", "").Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		out := map[string]db.TaskResult{}
		for _, row := range answer.Todos {
			if row.ID == task.ID && row.TaskResults != nil {
				for _, r := range *row.TaskResults {
					out[r.Item] = r
				}
			}
		}
		return out
	}
	rows := list(e)
	if len(rows) != 2 {
		t.Fatalf("initial list: %+v", rows)
	}
	id := rows["A1"].ID
	path := func(todo string) string { return "/api/v1/todos/" + todo + "/results/" + id + "/seen" }
	if r := e.doAs("answer", "PUT", path(task.ID), ""); r.Code != http.StatusForbidden {
		t.Fatalf("role: %d", r.Code)
	}
	if r := e.do("PUT", path(other.ID), ""); r.Code != http.StatusNotFound {
		t.Fatalf("other task: %d", r.Code)
	}
	for range 2 {
		var ack struct {
			ID string `json:"result_id"`
		}
		if err := json.Unmarshal(e.must("PUT", path(task.ID), "").Body.Bytes(), &ack); err != nil || ack.ID != id {
			t.Fatalf("ack: %+v, %v", ack, err)
		}
	}
	again := &todoEnv{t: t, s: newServiceOn(t, e.f, d), f: e.f}
	rows = list(again)
	if len(rows) != 2 || !rows["A1"].Seen || rows["B1"].Seen {
		t.Fatalf("reloaded: %+v", rows)
	}
}

func TestTaskResultAgentPublication(t *testing.T) {
	d := todoTestDB(t)
	s, hub := newTaskServiceOn(t, d)
	task := startedTask(t, s, hub)
	ctx := t.Context()
	at := time.Now().UTC()
	row := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateUnread, Status: proto.StatusDone, UpdatedAt: at}
	hub.setSessions("box", row)
	answer := proto.Item{ID: "final-item", Role: "assistant", Kind: proto.KindText, TS: at, Text: "Verified answer"}
	hub.setItems(answer)
	s.publishAgentResult(ctx, task, "box", "s1")
	get := func() db.TaskResult {
		t.Helper()
		results, err := d.CurrentTaskResults(ctx, []string{task.ID})
		if err != nil || len(results[task.ID]) != 1 {
			t.Fatalf("publication: %+v, %v", results, err)
		}
		return results[task.ID][0]
	}
	first := get()
	if first.Item != answer.ID || first.Session != "s1" || first.Text != answer.Text {
		t.Fatalf("item link: %+v", first)
	}
	hub.setItems(answer, proto.Item{ID: "end-item", Kind: "turn_duration", TS: at.Add(time.Millisecond)})
	s.publishAgentResult(ctx, task, "box", "s1")
	if again := get(); again.ID != first.ID {
		t.Fatalf("replay changed ID: %+v", again)
	}
}
