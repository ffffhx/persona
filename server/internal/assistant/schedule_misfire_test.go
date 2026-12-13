package assistant

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"sync"
	"testing"
	"time"
)

func misfireTask(id string, at time.Time) Task {
	return Task{ID: id, Title: id, Prompt: "check", Enabled: true, Repeat: repeatDaily, Time: at.Format("15:04"), ArmedAt: at.Add(-time.Hour)}
}

func setMisfireOnline(f *fakeHub, online bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices = []Device{{ID: "server", Name: "Computer", Online: online, Reachable: online}}
}

func TestMisfirePendingPersistsAndConcurrentWakeDispatchesOnce(t *testing.T) {
	s, f, st := scheduleStorageFixture(t)
	ctx := t.Context()
	day := time.Date(2026, 12, 10, 9, 0, 0, 0, s.location(ctx))
	setTasks(s, misfireTask("morning", day))
	setMisfireOnline(f, false)
	s.runDue(ctx, day)
	s.sched.inflight.Wait()
	task, _ := taskByID(s, "morning")
	if task.LastStatus != "pending_catchup" || !task.ScheduledFor.Equal(day) || !task.CatchupDeadline.Equal(day.Add(4*time.Hour)) || scheduleSendCount(f) != 0 {
		t.Fatalf("offline occurrence: %+v", task)
	}
	s = newServiceOn(t, f, st)
	setMisfireOnline(f, true)
	wake := day.Add(90 * time.Minute)
	var ticks sync.WaitGroup
	for range 8 {
		ticks.Add(1)
		go func() { defer ticks.Done(); s.runDue(ctx, wake) }()
	}
	ticks.Wait()
	s.sched.inflight.Wait()
	task, _ = taskByID(s, "morning")
	r := lastRunOf(t, s, "morning")
	if task.LastStatus != "caught_up" || !task.CatchupDeadline.IsZero() || !r.Catchup || !r.Due.Equal(day) {
		t.Fatalf("recovered: %+v, %+v", task, r)
	}
	s = newServiceOn(t, f, st)
	for _, online := range []bool{false, true, false, true} {
		setMisfireOnline(f, online)
		s.runDue(ctx, wake.Add(time.Minute))
		s.sched.inflight.Wait()
	}
	if n := scheduleSendCount(f); n != 1 {
		t.Fatalf("after concurrent ticks, restart and reconnect: %d sends", n)
	}
}

func TestMisfireDeadlineAndDisabledWindow(t *testing.T) {
	for _, window := range []int{0, 20} {
		t.Run(time.Duration(window).String(), func(t *testing.T) {
			s, f, _ := scheduleStorageFixture(t)
			now := time.Date(2026, 12, 10, 9, 0, 0, 0, s.location(t.Context()))
			task := misfireTask("test", now)
			task.CatchupWindowMinutes = &window
			setTasks(s, task)
			setMisfireOnline(f, false)
			s.runDue(t.Context(), now)
			s.sched.inflight.Wait()
			setMisfireOnline(f, true)
			s.runDue(t.Context(), now.Add(20*time.Minute))
			s.sched.inflight.Wait()
			task, _ = taskByID(s, "test")
			r := lastRunOf(t, s, "test")
			if task.LastStatus != runSkipped || !task.CatchupDeadline.IsZero() || r.Catchup || scheduleSendCount(f) != 0 {
				t.Fatalf("skip: %+v %+v", task, r)
			}
			if window > 0 && r.NotReady {
				t.Fatalf("expiry recorded as readiness failure: %+v", r)
			}
		})
	}
}

func TestMisfireStaggerByOriginalTime(t *testing.T) {
	s, f, st := scheduleStorageFixture(t)
	ctx := t.Context()
	day := time.Date(2026, 12, 10, 8, 0, 0, 0, s.location(ctx))
	eight, nine, half := misfireTask("eight", day), misfireTask("nine", day.Add(time.Hour)), misfireTask("half", day.Add(90*time.Minute))
	setTasks(s, half, nine, eight)
	setMisfireOnline(f, false)
	for _, minutes := range []int{0, 60, 90} {
		s.runDue(ctx, day.Add(time.Duration(minutes)*time.Minute))
		s.sched.inflight.Wait()
	}
	setMisfireOnline(f, true)
	wake := day.Add(150 * time.Minute)
	for i, id := range []string{"eight", "nine", "half"} {
		// Force persistence of the global spacing across restarts, including a wake notification just before eligibility.
		at := wake.Add(time.Duration(i) * catchupSpacing)
		s = newServiceOn(t, f, st)
		if i > 0 {
			s.runDue(ctx, at.Add(-time.Nanosecond))
			s.sched.inflight.Wait()
			if scheduleSendCount(f) != i {
				t.Fatal("dispatched before spacing elapsed")
			}
		}
		s.runDue(ctx, at)
		s.sched.inflight.Wait()
		task, _ := taskByID(s, id)
		if task.LastStatus != "caught_up" || scheduleSendCount(f) != i+1 {
			t.Fatalf("slot %d: %+v, sends %d", i, task, scheduleSendCount(f))
		}
	}
}

func TestMisfireSupersedesOldCycle(t *testing.T) {
	s, f, _ := scheduleStorageFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, s.location(ctx))
	task := misfireTask("patrol", at)
	task.Repeat, task.At, task.EveryMinutes = repeatInterval, at, 30
	setTasks(s, task)
	setMisfireOnline(f, false)
	s.runDue(ctx, at)
	s.sched.inflight.Wait()
	setMisfireOnline(f, true)
	wake := at.Add(48*time.Hour + 45*time.Minute)
	s.runDue(ctx, wake)
	s.sched.inflight.Wait()
	s.runDue(ctx, wake.Add(time.Minute))
	s.sched.inflight.Wait()
	_, runs := scheduleState(s)
	if scheduleSendCount(f) != 1 || len(runs) != 3 || !runs[1].Due.Equal(at) || runs[1].Status != runSkipped || !runs[2].Due.Equal(wake.Add(-15*time.Minute)) || !runs[2].Catchup {
		t.Fatalf("superseded history: %+v", runs)
	}
}

func TestMisfireOriginMustReconnect(t *testing.T) {
	s, f, _ := scheduleStorageFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, s.location(ctx))
	task := misfireTask("origin", at)
	task.MachineID, task.SessionID = "laptop", "existing-chat"
	setTasks(s, task)
	f.devices = []Device{{ID: "server", Online: true}, {ID: "laptop"}}
	s.runDue(ctx, at)
	s.sched.inflight.Wait()
	// The target then disappears from the device list altogether. The online main machine cannot take its work.
	setMisfireOnline(f, true)
	s.runDue(ctx, at.Add(time.Minute))
	s.sched.inflight.Wait()
	row, _ := taskByID(s, task.ID)
	if row.LastStatus != "pending_catchup" || scheduleSendCount(f) != 0 {
		t.Fatalf("disappeared target: %+v", row)
	}
}

func TestMisfireBusyLauncherYieldsToNextOccurrence(t *testing.T) {
	s, f, _ := scheduleStorageFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, s.location(ctx))
	setTasks(s, misfireTask("first", at), misfireTask("second", at.Add(time.Minute)))
	setMisfireOnline(f, false)
	s.runDue(ctx, at)
	s.runDue(ctx, at.Add(time.Minute))
	s.sched.inflight.Wait()
	setMisfireOnline(f, true)
	f.nodes = map[string]nodeAnswer{DeviceAssistantSend: func(machine string, p json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: proto.CodeAgyProfileBusy, Message: "slots busy"}
	}}
	wake := at.Add(time.Hour)
	s.runDue(ctx, wake)
	s.sched.inflight.Wait()
	row, _ := taskByID(s, "first")
	if row.LastStatus != "pending_catchup" || !row.ScheduledFor.Equal(at) {
		t.Fatalf("busy before admission: %+v", row)
	}
	refusedCalls := scheduleSendCount(f)
	f.mu.Lock()
	delete(f.nodes, DeviceAssistantSend)
	f.mu.Unlock()
	s.runDue(ctx, wake.Add(catchupSpacing))
	s.sched.inflight.Wait()
	row, _ = taskByID(s, "second")
	if row.LastStatus != "caught_up" {
		t.Fatalf("starved behind refused launcher: %+v", row)
	}
	s.runDue(ctx, wake.Add(2*catchupSpacing))
	s.sched.inflight.Wait()
	row, _ = taskByID(s, "first")
	if row.LastStatus != "caught_up" || scheduleSendCount(f) != refusedCalls+2 {
		t.Fatalf("busy launcher recovered: %+v", row)
	}
}

func TestMisfireSparseExpiredOccurrence(t *testing.T) {
	at := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 9, 0, 0, 0, time.UTC)
	}
	for _, tc := range []struct {
		name            string
		task            Task
		last, now, want time.Time
	}{
		{"weekly", Task{Repeat: repeatDaily, Time: "09:00", Weekdays: []int{1}}, at(2026, 11, 30), at(2026, 12, 10), at(2026, 12, 7)},
		{"monthly", Task{Repeat: repeatCron, Cron: "0 9 1 * *"}, at(2026, 9, 1), at(2026, 12, 10), at(2026, 12, 1)},
		{"leap", Task{Repeat: repeatCron, Cron: "0 9 29 2 *"}, at(2016, 2, 29), at(2026, 12, 10), at(2024, 2, 29)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.task.LastRun = tc.last
			if got := currentOccurrence(tc.task, tc.now, time.UTC); !got.Equal(tc.want) {
				t.Fatalf("latest %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMisfireCatchupRuntimeAwayDefersAndRecovers(t *testing.T) {
	s, f, _ := scheduleStorageFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, s.location(ctx))
	task := misfireTask("agy-patrol", at)
	task.RunMachineID, task.RunSessionID, task.RunLauncher = "server", "agy-pro-sess-1", "claude"
	f.mu.Lock()
	f.known["agy-pro-sess-1"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "agy-pro-sess-1", Status: proto.StatusIdle})
	setTasks(s, task)
	setMisfireOnline(f, false)
	s.runDue(ctx, at)
	s.sched.inflight.Wait()

	setMisfireOnline(f, true)
	f.nodes = map[string]nodeAnswer{DeviceAssistantSend: func(machine string, p json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: codeRuntimeAway, Message: "AGY companion reconnecting"}
	}}
	wake := at.Add(45 * time.Minute)
	s.runDue(ctx, wake)
	s.sched.inflight.Wait()

	row, _ := taskByID(s, task.ID)
	_, runs := scheduleState(s)
	if row.LastStatus != "pending_catchup" || !row.ScheduledFor.Equal(at) || row.CatchupDeadline.IsZero() {
		t.Fatalf("transient runtime_away should keep catch-up pending: %+v", row)
	}
	for _, run := range runs {
		if run.RefID == task.ID {
			t.Fatalf("transient runtime_away should not record a permanent failure: %+v", run)
		}
	}

	// Companion reconnects before the next catch-up retry tick.
	f.mu.Lock()
	delete(f.nodes, DeviceAssistantSend)
	f.mu.Unlock()
	s.runDue(ctx, wake.Add(catchupSpacing))
	s.sched.inflight.Wait()

	row, _ = taskByID(s, task.ID)
	r := lastRunOf(t, s, task.ID)
	if row.LastStatus != "caught_up" || !row.CatchupDeadline.IsZero() || !r.Catchup || r.Status != runOK {
		t.Fatalf("recovered catch-up: row=%+v run=%+v", row, r)
	}
}

func TestMisfireCatchupRuntimeAwayBackoffAndBound(t *testing.T) {
	s, f, _ := scheduleStorageFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, s.location(ctx))
	task := misfireTask("agy-down", at)
	task.RunMachineID, task.RunSessionID, task.RunLauncher = "server", "agy-pro-sess-down", "claude"
	setTasks(s, task)
	setMisfireOnline(f, false)
	s.runDue(ctx, at)
	s.sched.inflight.Wait()

	setMisfireOnline(f, true)
	f.nodes = map[string]nodeAnswer{DeviceAssistantSend: func(machine string, p json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: codeRuntimeAway, Message: "AGY companion offline"}
	}}

	cursor := at.Add(30 * time.Minute)
	// Attempt 1 (deferred, backoff 30s)
	s.runDue(ctx, cursor)
	s.sched.inflight.Wait()
	if calls := scheduleSendCount(f); calls != 1 {
		t.Fatalf("attempt 1 calls=%d, want 1", calls)
	}

	// Attempt 2 at +30s (deferred, backoff 60s)
	cursor = cursor.Add(catchupSpacing)
	s.runDue(ctx, cursor)
	s.sched.inflight.Wait()
	if calls := scheduleSendCount(f); calls != 2 {
		t.Fatalf("attempt 2 calls=%d, want 2", calls)
	}

	// Only +30s later: still inside 60s backoff, must not fire yet.
	s.runDue(ctx, cursor.Add(catchupSpacing))
	s.sched.inflight.Wait()
	if calls := scheduleSendCount(f); calls != 2 {
		t.Fatalf("during 60s backoff calls=%d, want 2", calls)
	}

	// Attempt 3 at +60s (deferred, backoff 120s), Attempt 4 at +120s (deferred, backoff 240s),
	// Attempt 5 at +240s exceeds max deferrals and records permanent failure.
	for i, step := range []time.Duration{2 * catchupSpacing, 4 * catchupSpacing, 8 * catchupSpacing} {
		cursor = cursor.Add(step)
		s.runDue(ctx, cursor)
		s.sched.inflight.Wait()
		if calls := scheduleSendCount(f); calls != 3+i {
			t.Fatalf("attempt %d calls=%d, want %d", 3+i, calls, 3+i)
		}
	}

	row, _ := taskByID(s, task.ID)
	r := lastRunOf(t, s, task.ID)
	if row.LastStatus != runFailed || !row.CatchupDeadline.IsZero() || r.Status != runFailed {
		t.Fatalf("after exhausting bounded retries: row=%+v run=%+v", row, r)
	}
}
