package assistant

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestCatchupWindowAPI(t *testing.T) {
	s, _, _ := scheduleStorageFixture(t)
	put := func(extra string, code int) Task {
		t.Helper()
		w := scheduleRequest(s, "PUT", "tasks/daily", "{"+taskStateBody+extra+"}")
		if w.Code != code {
			t.Fatalf("PUT %s: %d %s", extra, w.Code, w.Body)
		}
		var out struct{ Task Task }
		if code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out.Task
	}
	if task := put("", 200); task.CatchupWindowMinutes == nil || *task.CatchupWindowMinutes != 240 {
		t.Fatalf("missing default on the wire: %+v", task)
	}
	for _, n := range []int{0, 1440, 75} {
		put(fmt.Sprintf(",\"catchup_window_minutes\":%d", n), 200)
		task := put(`,"scheduled_for":"2030-01-01T00:00:00Z","catchup_deadline":"2030-01-01T01:00:00Z","last_catchup_at":"2030-01-01T01:00:00Z"`, 200)
		if task.catchupWindowMinutes() != n || !task.ScheduledFor.IsZero() || !task.CatchupDeadline.IsZero() || !task.LastCatchupAt.IsZero() {
			t.Fatalf("legacy edit changed configuration or claimed a run: %+v", task)
		}
	}
	for _, bad := range []string{"-1", "1441", "0.5", "\"60\""} {
		put(",\"catchup_window_minutes\":"+bad, 400)
	}
}

func TestCatchupPendingEdit(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	due := now.Add(-30 * time.Minute)
	old := Task{ID: "daily", Enabled: true, Repeat: repeatDaily, Time: "09:00",
		ScheduledFor: due, CatchupDeadline: due.Add(4 * time.Hour), LastRun: due, LastStatus: "pending_catchup"}
	for _, tc := range []struct {
		name   string
		change func(*Task)
		keep   bool
	}{
		{"disable", func(task *Task) { task.Enabled = false }, false},
		{"retime", func(task *Task) { task.Time = "10:00" }, false},
		{"turn off catch-up", func(task *Task) { n := 0; task.CatchupWindowMinutes = &n }, false},
		{"adjust window", func(task *Task) { n := 60; task.CatchupWindowMinutes = &n }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := old
			tc.change(&task)
			rearm(old, &task, now)
			if tc.keep {
				if !task.CatchupDeadline.Equal(due.Add(time.Hour)) || !task.ScheduledFor.Equal(due) {
					t.Fatalf("wrong deadline: %+v", task)
				}
			} else if !task.CatchupDeadline.IsZero() || task.LastStatus != runSkipped {
				t.Fatalf("pending after edit: %+v", task)
			}
		})
	}
}

func TestManualRunConsumesPendingCatchup(t *testing.T) {
	s, f, _ := scheduleStorageFixture(t)
	now := time.Now().UTC().Truncate(time.Minute)
	due := now.Add(-time.Hour)
	task := Task{ID: "manual", Title: "Manual start", Prompt: "check", Repeat: repeatInterval,
		Enabled: true, At: now.Add(time.Hour), EveryMinutes: 120,
		LastRun: due, ScheduledFor: due, CatchupDeadline: due.Add(4 * time.Hour), LastStatus: "pending_catchup"}
	setTasks(s, task)
	w := scheduleRequest(s, "POST", "tasks/manual/run", "")
	if w.Code != 200 {
		t.Fatalf("manual start: %d %s", w.Code, w.Body)
	}
	s.runDue(t.Context(), now.Add(time.Minute))
	s.sched.inflight.Wait()
	got, _ := taskByID(s, "manual")
	if !got.CatchupDeadline.IsZero() || scheduleSendCount(f) != 1 {
		t.Fatalf("manual start left an outstanding occurrence: %+v", got)
	}
}
