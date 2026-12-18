package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedFreshRunConversation(t *testing.T, s *Service, f *fakeHub, taskID, convID, status string) {
	t.Helper()
	ctx := context.Background()
	f.known[convID] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: convID, MachineID: "server", Assistant: true, Status: status},
	)
	setTasks(s, Task{
		ID: taskID, Title: "Periodic patrol", Prompt: "Check status",
		Repeat: repeatDaily, Time: "09:00", Enabled: true, FreshEachRun: true,
		MachineID: "server", RunMachineID: "server", RunSessionID: convID,
	})
	s.originSet(ctx, "server", convID, OriginTask, taskID, "")
}

// A task planned from a fresh_each_run routine conversation gets Main as its durable supervisor (keeping the run's
// origin for its card/end notice). With routine supervision off, explicit worker closeout closes the todo and relays
// the conclusion to Main without invoking the judge or any resident background supervisor.
func TestFreshEachRunPlanSupervisedByMainAndAutoClosesOnSubmission(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	off := false
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &off })
	seedFreshRunConversation(t, s, f, "sched_fresh_1", "fresh1", proto.StatusWorking)

	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Read-only patrol check", "prompt": "Inspect logs and report findings",
		"machine": "box", "cwd": "/code/app", "readonly": true,
		"why": "Scheduled check", "done_when": []string{"Report findings"}, "expect_minutes": 15,
	}}})
	if _, err := s.toolTaskPlan(ctx, "fresh1", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "agent linked", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	if todo.Origin != "fresh1" {
		t.Fatalf("Origin = %q, want fresh1", todo.Origin)
	}
	if todo.Supervision == nil || todo.Supervision.Supervisor != "conv1" {
		t.Fatalf("Supervision = %+v, want Supervisor conv1", todo.Supervision)
	}
	if !s.workerSubmitsToMain(ctx, todo) {
		t.Fatal("expected fresh_each_run main-supervised task to use workerSubmitsToMain")
	}

	agentTurn(s, f, proto.StatusWorking, "", 0)
	at := time.Now()
	answer := "<closeout status=\"done\">\ndid: patrol check found no anomalies\n</closeout>"
	f.mu.Lock()
	f.items = []proto.Item{
		{Kind: proto.KindText, Role: "user", Text: "Inspect logs and report findings", TS: at},
		{Kind: proto.KindText, Role: "assistant", Text: answer, TS: at},
	}
	f.mu.Unlock()
	agentTurn(s, f, proto.StatusDone, answer, 0)

	cur := todoNow(s, todo.ID)
	if cur.DoneAt == nil || cur.DoneBy != db.DoneByAuto {
		t.Fatalf("expected auto-closed task, got done_at=%v done_by=%q", cur.DoneAt, cur.DoneBy)
	}
	if f.judged != 0 {
		t.Fatalf("judge was called %d time(s); explicit submission should close without judge", f.judged)
	}
	waitFor(t, "conclusion relayed to main", func() bool {
		return strings.Contains(strings.Join(f.noticesTo("conv1"), "\n"), "patrol check found no anomalies")
	})
}

// An existing open task orphaned under an ended fresh_each_run supervisor is handed over to Main and signalled once,
// even if an earlier sigOrphaned was already recorded as sent to the dead routine conversation.
func TestFreshEachRunOrphanedTaskHandedOverToMain(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	seedFreshRunConversation(t, s, f, "sched_fresh_2", "fresh2", proto.StatusIdle)

	todo, err := s.createTodo(ctx, "Legacy patrol inspection", "Check cluster health", "fresh2", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "fresh2", []string{"Health verified"}, 15)
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Legacy patrol inspection", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.setSessions("box", closedAgent(now.Add(-time.Hour)))
	s.orphanWatch(ctx, now)
	o, ok := s.orphanOf(todo.ID)
	if !ok || o.Reason != orphanClosed {
		t.Fatalf("orphanOf = %+v %v, want closed", o, ok)
	}
	// Simulate that sigOrphaned was already sent earlier to the ephemeral fresh2 conversation.
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.sent[todo.ID+"|"+sigOrphaned] = o.key
	s.supervise.mu.Unlock()

	s.superviseWatch(ctx, now.Add(time.Minute))
	got := todoNow(s, todo.ID)
	if got.Supervision.Supervisor != "conv1" {
		t.Fatalf("Supervisor = %q, want conv1 after orphan handover", got.Supervision.Supervisor)
	}
	waitFor(t, "main receives orphaned supervision signal", func() bool {
		return reviewsTold(f, "conv1", todo.ID) == 1
	})
	if !strings.Contains(strings.Join(f.noticesTo("conv1"), "\n"), "signal=orphaned") {
		t.Fatalf("expected signal=orphaned in main notice, got %q", f.noticesTo("conv1"))
	}

	// Idempotent: subsequent watch passes do not re-send sigOrphaned to Main.
	s.superviseWatch(ctx, now.Add(10*time.Minute))
	s.sendDigest(ctx)
	if n := reviewsTold(f, "conv1", todo.ID); n != 1 {
		t.Fatalf("main told %d times, want 1", n)
	}
}

// An ordinary side conversation's orphaned task stays with it during sideReviewAfter, then hands over to Main once
// the side conversation is away; a leader conversation keeps its own orphaned task.
func TestSideConversationOrphanedTaskHandedOverAfterTimeout(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	f.known["side1"] = true
	listSide(f, proto.StatusIdle)

	todo, err := s.createTodo(ctx, "Side orphan task", "Inspect", "side1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "side1", nil, 15)
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Side orphan task", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.setSessions("box", closedAgent(now.Add(-2*time.Hour)))
	s.orphanWatch(ctx, now)

	// Within sideReviewAfter, stays with side1.
	s.superviseWatch(ctx, now.Add(10*time.Minute))
	if sup := todoNow(s, todo.ID).Supervision.Supervisor; sup != "side1" {
		t.Fatalf("handed over too early to %q", sup)
	}
	// Past sideReviewAfter with side1 working, still stays with side1.
	listSide(f, proto.StatusWorking)
	s.superviseWatch(ctx, now.Add(time.Hour))
	if sup := todoNow(s, todo.ID).Supervision.Supervisor; sup != "side1" {
		t.Fatalf("handed over while side1 is working to %q", sup)
	}
	// Past sideReviewAfter with side1 idle, hands over to conv1 and delivers sigOrphaned.
	listSide(f, proto.StatusIdle)
	s.superviseWatch(ctx, now.Add(time.Hour))
	if sup := todoNow(s, todo.ID).Supervision.Supervisor; sup != "conv1" {
		t.Fatalf("Supervisor = %q, want conv1", sup)
	}
	waitFor(t, "main receives handed-over orphan", func() bool {
		return reviewsTold(f, "conv1", todo.ID) >= 1
	})
}

// When MainSupervisesOwnTasks is false (listRoutineUpdates on), a side/routine conversation's pending review handed
// over to Main must still be delivered to Main instead of being silently dropped into listOnly.
func TestHandedOverSideReviewNotSwallowedWhenRoutineSupervisionOff(t *testing.T) {
	s, f, todo := sideReviewFixture(t)
	ctx := context.Background()
	off := false
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &off })

	s.superviseWatch(ctx, time.Now().Add(time.Hour))
	got := todoNow(s, todo.ID)
	if got.Supervision.Supervisor != "conv1" {
		t.Fatalf("Supervisor = %q, want conv1", got.Supervision.Supervisor)
	}
	if s.routineTaskUpdate(superviseSignal{Todo: todo.ID, Kind: sigReview}) {
		t.Fatal("handed-over side review must not be treated as a list-only routine update")
	}
	waitFor(t, "main receives handed-over review even with routine supervision off", func() bool {
		return reviewsTold(f, "conv1", todo.ID) == 1
	})
}

// sendDigest must route supervision signals to Main when the target side conversation is archived or is an ended
// fresh_each_run conversation, rather than delivering into the dead conversation.
func TestSendDigestRedirectsArchivedOrFinishedFreshRunSupervisorToMain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Service, f *fakeHub) string
	}{
		{
			name: "archived_side_conversation",
			setup: func(t *testing.T, s *Service, f *fakeHub) string {
				f.known["side_arch"] = true
				f.setSessions("server",
					proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
					proto.Session{SessionID: "side_arch", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Archived: true},
				)
				return "side_arch"
			},
		},
		{
			name: "ended_fresh_each_run_conversation",
			setup: func(t *testing.T, s *Service, f *fakeHub) string {
				seedFreshRunConversation(t, s, f, "sched_fresh_3", "fresh3", proto.StatusIdle)
				return "fresh3"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			ctx := context.Background()
			sup := tc.setup(t, s, f)
			todo, err := s.createTodo(ctx, "Orphaned redirect check", "Check", sup, "")
			if err != nil {
				t.Fatal(err)
			}
			s.superviseTodo(ctx, todo.ID, sup, nil, 15)
			if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Orphaned redirect check", "/code/app", "claude"); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			f.setSessions("box", closedAgent(now.Add(-time.Hour)))
			s.orphanWatch(ctx, now)
			g, ok := s.orphanSignal(todoNow(s, todo.ID))
			if !ok {
				t.Fatal("expected orphan signal")
			}
			g.At = now.Add(-time.Minute)
			s.signal(g)
			waitFor(t, "redirected to main", func() bool { return reviewsTold(f, "conv1", todo.ID) == 1 })
			if n := reviewsTold(f, sup, todo.ID); n != 0 {
				t.Fatalf("dead supervisor %s received %d digest(s), want 0", sup, n)
			}
		})
	}
}
