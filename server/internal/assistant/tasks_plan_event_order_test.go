package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type recordedEvent struct {
	Type string    `json:"type"`
	Plan *TaskPlan `json:"plan,omitempty"`
	Item *FeedItem `json:"item,omitempty"`
}

func decodeRecordedEvents(t *testing.T, f *fakeHub) []recordedEvent {
	t.Helper()
	f.mu.Lock()
	raw := append([]json.RawMessage(nil), f.rawEvents...)
	f.mu.Unlock()
	out := make([]recordedEvent, 0, len(raw))
	for _, msg := range raw {
		var ev recordedEvent
		if err := json.Unmarshal(msg, &ev); err != nil {
			t.Fatalf("unmarshal broadcast %s: %v", string(msg), err)
		}
		out = append(out, ev)
	}
	return out
}

func TestTaskPlanAutoStartEventOrderAndTaskCardTitle(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	if _, err := s.toolTaskPlan(ctx, "conv1", planArgs(true)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "auto-started task agent link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)

	events := decodeRecordedEvents(t, f)
	idxPlanStarted := -1
	idxFeedTask := -1
	idxFeedPlan := -1
	for i, ev := range events {
		if ev.Type == "task_plan" && ev.Plan != nil {
			if ev.Plan.State == planOpen {
				t.Fatalf("auto-start plan must never broadcast open task_plan (event %d)", i)
			}
			if ev.Plan.State == planStarted && idxPlanStarted < 0 {
				if len(ev.Plan.Tasks) != 1 || ev.Plan.Tasks[0].TodoID != todo.ID {
					t.Fatalf("task_plan(started) missing todo_id: %+v", ev.Plan.Tasks)
				}
				idxPlanStarted = i
			}
		}
		if ev.Type == "assistant_feed" && ev.Item != nil {
			switch ev.Item.Kind {
			case feedTask:
				if idxFeedTask < 0 {
					idxFeedTask = i
					var body taskCardBody
					if err := json.Unmarshal(ev.Item.Body, &body); err != nil {
						t.Fatalf("feedTask body: %v (%s)", err, string(ev.Item.Body))
					}
					if body.Title != todo.Title {
						t.Fatalf("feedTask title = %q, want %q", body.Title, todo.Title)
					}
				}
			case feedPlan:
				if idxFeedPlan < 0 {
					idxFeedPlan = i
					var body struct {
						Plan *TaskPlan `json:"plan"`
					}
					if err := json.Unmarshal(ev.Item.Body, &body); err != nil || body.Plan == nil {
						t.Fatalf("feedPlan body: %v (%s)", err, string(ev.Item.Body))
					}
					if body.Plan.State != planStarted {
						t.Fatalf("auto-start feedPlan body state = %q, want %q", body.Plan.State, planStarted)
					}
					if len(body.Plan.Tasks) != 1 || body.Plan.Tasks[0].TodoID != todo.ID {
						t.Fatalf("auto-start feedPlan body missing todo_id: %+v", body.Plan.Tasks)
					}
				}
			}
		}
	}
	if idxPlanStarted < 0 || idxFeedTask < 0 || idxFeedPlan < 0 {
		t.Fatalf("missing events: task_plan(started)=%d feedTask=%d feedPlan=%d", idxPlanStarted, idxFeedTask, idxFeedPlan)
	}
	if !(idxPlanStarted < idxFeedTask && idxPlanStarted < idxFeedPlan) {
		t.Fatalf("event order inverted: task_plan(started)=%d feedTask=%d feedPlan=%d", idxPlanStarted, idxFeedTask, idxFeedPlan)
	}
}

type failUpdatePlanMemStore struct {
	*memStore
	plans map[string]db.TaskPlanRow
	feed  []db.FeedRow
	err   error
}

func (w *failUpdatePlanMemStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	if w.plans == nil {
		w.plans = map[string]db.TaskPlanRow{}
	}
	w.plans[row.ID] = row
	return nil
}

func (w *failUpdatePlanMemStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	row, ok := w.plans[id]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (w *failUpdatePlanMemStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	var out []db.TaskPlanRow
	for _, id := range ids {
		if row, ok := w.plans[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (w *failUpdatePlanMemStore) UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error) {
	return false, w.err
}

func (w *failUpdatePlanMemStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	w.feed = append(w.feed, row)
	return nil
}

func (w *failUpdatePlanMemStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	var out []db.FeedRow
	for _, r := range w.feed {
		if r.Conversation == conversation {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestTaskPlanAutoStartFailureFallsBackToOpenFeed(t *testing.T) {
	store := &failUpdatePlanMemStore{memStore: &memStore{}, err: errors.New("simulated movePlan failure")}
	s, f := newTaskServiceOn(t, store)
	ctx := context.Background()

	if _, err := s.toolTaskPlan(ctx, "conv1", planArgs(true)); err == nil || err.Error() != "simulated movePlan failure" {
		t.Fatalf("expected simulated movePlan failure, got %v", err)
	}
	items, plans, err := s.feed(ctx, "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var planItem *FeedItem
	for i := range items {
		if items[i].Kind == feedPlan {
			planItem = &items[i]
		}
	}
	if planItem == nil {
		t.Fatal("failed auto-start must still fall back to writing feedPlan so the plan is not lost")
	}
	p := plans[planItem.Ref]
	if p == nil || p.State != planOpen {
		t.Fatalf("fallback plan state = %+v, want open", p)
	}
	events := decodeRecordedEvents(t, f)
	idxPlanOpen, idxFeedPlan := -1, -1
	for i, ev := range events {
		if ev.Type == "task_plan" && ev.Plan != nil && ev.Plan.ID == planItem.Ref && ev.Plan.State == planOpen && idxPlanOpen < 0 {
			idxPlanOpen = i
		}
		if ev.Type == "assistant_feed" && ev.Item != nil && ev.Item.Kind == feedPlan && ev.Item.Ref == planItem.Ref && idxFeedPlan < 0 {
			idxFeedPlan = i
		}
	}
	if idxPlanOpen < 0 || idxFeedPlan < 0 || idxPlanOpen >= idxFeedPlan {
		t.Fatalf("fallback open plan must broadcast task_plan(open) before feedPlan: task_plan=%d feedPlan=%d", idxPlanOpen, idxFeedPlan)
	}
}

func TestTaskPlanWaitingAndManualStartEventOrder(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	if _, err := s.toolTaskPlan(ctx, "conv1", planArgs(false)); err != nil {
		t.Fatal(err)
	}
	events := decodeRecordedEvents(t, f)
	idxPlanOpen, idxFeedPlan := -1, -1
	var planID string
	for i, ev := range events {
		if ev.Type == "task_plan" && ev.Plan != nil && ev.Plan.State == planOpen && idxPlanOpen < 0 {
			idxPlanOpen = i
			planID = ev.Plan.ID
		}
		if ev.Type == "assistant_feed" && ev.Item != nil && ev.Item.Kind == feedPlan && idxFeedPlan < 0 {
			idxFeedPlan = i
		}
	}
	if idxPlanOpen < 0 || idxFeedPlan < 0 || idxPlanOpen >= idxFeedPlan {
		t.Fatalf("waiting plan must broadcast task_plan(open) before feedPlan: task_plan=%d feedPlan=%d", idxPlanOpen, idxFeedPlan)
	}

	// Reset recorded events and verify manual startPlan emits task_plan(started) BEFORE feedTask (with title).
	f.mu.Lock()
	f.rawEvents = nil
	f.mu.Unlock()

	started, err := s.startPlan(ctx, planID, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "manual start agent link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)

	startEvents := decodeRecordedEvents(t, f)
	idxPlanStarted, idxFeedTask := -1, -1
	for i, ev := range startEvents {
		if ev.Type == "task_plan" && ev.Plan != nil && ev.Plan.ID == started.ID && ev.Plan.State == planStarted && idxPlanStarted < 0 {
			if len(ev.Plan.Tasks) != 1 || ev.Plan.Tasks[0].TodoID != todo.ID {
				t.Fatalf("manual start task_plan(started) missing todo_id: %+v", ev.Plan.Tasks)
			}
			idxPlanStarted = i
		}
		if ev.Type == "assistant_feed" && ev.Item != nil && ev.Item.Kind == feedTask && ev.Item.Ref == todo.ID && idxFeedTask < 0 {
			idxFeedTask = i
			var body taskCardBody
			if err := json.Unmarshal(ev.Item.Body, &body); err != nil {
				t.Fatalf("manual start feedTask body: %v", err)
			}
			if body.Title != todo.Title {
				t.Fatalf("manual start feedTask title = %q, want %q", body.Title, todo.Title)
			}
		}
	}
	if idxPlanStarted < 0 || idxFeedTask < 0 || idxPlanStarted >= idxFeedTask {
		t.Fatalf("manual startPlan must broadcast task_plan(started) before feedTask: task_plan=%d feedTask=%d", idxPlanStarted, idxFeedTask)
	}
}

func TestDirectAgentStartTaskCardIncludesTitleAndAgent(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	args := json.RawMessage(`{"machine":"box","cwd":"/code/app","title":"排查闪动问题","prompt":"排查主对话任务卡片闪动"}`)
	if _, err := s.runTool(ctx, "server", "conv1", "agent_start", args); err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	if len(todo.Agents) != 1 {
		t.Fatalf("expected 1 linked agent, got %+v", todo.Agents)
	}
	events := decodeRecordedEvents(t, f)
	var got *taskCardBody
	for _, ev := range events {
		if ev.Type == "assistant_feed" && ev.Item != nil && ev.Item.Kind == feedTask && ev.Item.Ref == todo.ID {
			var b taskCardBody
			if err := json.Unmarshal(ev.Item.Body, &b); err != nil {
				t.Fatalf("feedTask body: %v", err)
			}
			got = &b
			break
		}
	}
	if got == nil {
		t.Fatal("missing feedTask broadcast for direct agent_start")
	}
	if got.Title != todo.Title || got.MachineID != todo.Agents[0].MachineID || got.SessionID != todo.Agents[0].SessionID {
		t.Fatalf("feedTask body = %+v, want title=%q mid=%q sid=%q", *got, todo.Title, todo.Agents[0].MachineID, todo.Agents[0].SessionID)
	}
}
