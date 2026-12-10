package assistant

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCatchupWindowLegacySettings(t *testing.T) {
	testCatchupLegacySettings(t, func(*testing.T) Store { return &memStore{} })
}

func TestCatchupWindowLegacyPostgres(t *testing.T) {
	testCatchupLegacySettings(t, func(t *testing.T) Store { return scheduleStore(t) })
}

func testCatchupLegacySettings(t *testing.T, freshStore func(*testing.T) Store) {
	t.Helper()
	for _, key := range []string{tasksKey, routinesKey} {
		t.Run(key, func(t *testing.T) {
			st := freshStore(t)
			// Literal pre-feature JSON exercises both the old routines migration and the current tasks list.
			old := json.RawMessage(`[{"id":"legacy","repeat":"daily","time":"08:00","enabled":true,"last_status":"skipped"}]`)
			if err := st.PutSetting(t.Context(), key, old); err != nil {
				t.Fatal(err)
			}
			s := newServiceOn(t, newFakeHub(), st)
			tasks, _ := scheduleState(s)
			if len(tasks) != 1 {
				t.Fatalf("loaded %d tasks", len(tasks))
			}
			task := tasks[0]
			if task.catchupWindowMinutes() != 240 || !task.CatchupDeadline.IsZero() || task.LastStatus != runSkipped {
				t.Fatalf("legacy settings: %+v", task)
			}
		})
	}
}

func TestCatchupSettingsSurviveReload(t *testing.T) {
	st := &memStore{}
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	off := 0
	tasks := []Task{
		{ID: "off", CatchupWindowMinutes: &off},
		{ID: "pending", ScheduledFor: now, CatchupDeadline: now.Add(time.Hour), LastCatchupAt: now.Add(-24 * time.Hour)},
	}
	if err := st.PutSetting(t.Context(), tasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	got, _ := scheduleState(newServiceOn(t, newFakeHub(), st))
	if len(got) != 2 || got[0].catchupWindowMinutes() != 0 || !got[1].ScheduledFor.Equal(now) ||
		!got[1].CatchupDeadline.Equal(tasks[1].CatchupDeadline) || !got[1].LastCatchupAt.Equal(tasks[1].LastCatchupAt) {
		t.Fatalf("reloaded settings: %+v", got)
	}
}
