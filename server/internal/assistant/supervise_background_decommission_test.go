package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestBackgroundDecommissionedByDefault verifies that the resident background supervisor LLM session is off by default
// (even when noBackground is false and MainSupervisesOwnTasks is nil or explicitly false), never auto-creates or wakes
// a background session, stops background round replacement, and routes supervision signals directly to Main.
func TestBackgroundDecommissionedByDefault(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	s.noBackground = false // match production hub default (no opt-in)
	ctx := context.Background()

	legacyBG := "bg_legacy"
	off := false
	setSettings(t, s, func(v *Settings) {
		v.MainSupervisesOwnTasks = nil
		v.BackgroundSupervisor = legacyBG
		v.BackgroundSupervisorMachineID = "server"
	})

	for name, flag := range map[string]*bool{"nil": nil, "explicit_false": &off} {
		setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = flag })
		cfg := s.settings(ctx)
		if s.backgroundOn(cfg) {
			t.Fatalf("%s: backgroundOn must be false by default", name)
		}
		if got, want := s.mainSupervisesOwnTasks(ctx), flag == nil; got != want {
			t.Fatalf("%s: mainSupervisesOwnTasks = %v, want %v", name, got, want)
		}
		if got := s.ownSupervisor(cfg); got != "conv1" {
			t.Fatalf("%s: ownSupervisor = %q, want conv1", name, got)
		}
	}

	if id, err := s.startBackground(ctx); err == nil || id != "" {
		t.Fatalf("startBackground must fail while decommissioned, got id=%q err=%v", id, err)
	}
	if id, gone := s.ensureBackground(ctx); id != "" || gone != legacyBG {
		t.Fatalf("ensureBackground = (%q, %q), want (\"\", %q)", id, gone, legacyBG)
	}
	if s.backgroundNeeded(s.settings(ctx), []superviseSignal{{Todo: todo.ID, Kind: sigIdle}}) {
		t.Fatal("backgroundNeeded must be false while decommissioned")
	}

	// Background round outgrown / replacement must be inert when decommissioned.
	s.background.rounds.mu.Lock()
	s.background.rounds.outgrown = map[string]string{legacyBG: "oversized"}
	s.background.rounds.mu.Unlock()
	if why := s.backgroundOutgrown(ctx, s.settings(ctx), legacyBG); why != "" {
		t.Fatalf("backgroundOutgrown = %q, want empty while decommissioned", why)
	}
	if got := s.replaceBackground(ctx, s.settings(ctx), legacyBG, "oversized"); got != legacyBG {
		t.Fatalf("replaceBackground = %q, want %q (no replacement started)", got, legacyBG)
	}
	if starts := conversationStarts(f); len(starts) != 0 {
		t.Fatalf("decommissioned paths must never start a conversation, got %d", len(starts))
	}

	// deliverDigest defensive guard: even if called with legacyBG as target, redirects to Main and never wakes legacyBG.
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	now := time.Now()
	s.deliverDigest(ctx, s.settings(ctx), legacyBG, []superviseSignal{{
		Todo: todo.ID, Kind: sigIdle, Key: "guard-1", Machine: "box", Session: "s1", At: now,
	}}, testWeb, now, time.Time{})
	waitFor(t, "defensive redirect reaches main", func() bool { return len(f.noticesTo("conv1")) >= 1 })
	if got := f.noticesTo(legacyBG); len(got) != 0 {
		t.Fatalf("legacy background supervisor must never be woken by deliverDigest, got %q", got)
	}
}

// TestBackgroundDecommissionD1_DrainRelaysSkipsDisabledBGAndRescuesToMain verifies blind-review finding D1:
// when a disabled legacy background supervisor session becomes idle with queued messages, drainRelays must NOT
// deliver to or wake it, and must rescue its queued messages to Main.
func TestBackgroundDecommissionD1_DrainRelaysSkipsDisabledBGAndRescuesToMain(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	s.noBackground = false
	legacyBG := "bg_legacy_idle"
	f.known[legacyBG] = true
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = legacyBG
		v.BackgroundSupervisorMachineID = "server"
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	s.queueRelay(legacyBG, relayMsg{
		From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "legacy queued supervision item", At: time.Now().UTC(),
	})

	s.drainRelays("server", []proto.Session{{
		SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle,
	}})

	waitFor(t, "rescued queued item reaches main", func() bool {
		return strings.Contains(strings.Join(f.noticesTo("conv1"), "\n"), "legacy queued supervision item")
	})
	if got := f.noticesTo(legacyBG); len(got) != 0 {
		t.Fatalf("drainRelays must NEVER wake disabled legacy BG, got %q", got)
	}
	if got := s.queuedFor(legacyBG); got != 0 {
		t.Fatalf("legacy BG queue should be empty after rescue, got %d", got)
	}
}

// TestBackgroundDecommissionD2_HotDisableRevokesBackgroundSupervisesPermissions verifies blind-review finding D2:
// disabling (including hot-disabling) the resident background supervisor immediately strips a legacy background
// supervisor session of permission to review, accept, or cancel tasks.
func TestBackgroundDecommissionD2_HotDisableRevokesBackgroundSupervisesPermissions(t *testing.T) {
	ctx := context.Background()

	t.Run("in_process_hot_disable", func(t *testing.T) {
		s, _, todo := newSupervisedService(t)
		enableResidentBackgroundForTest(s)
		legacyBG := "bg_hot_off"
		setSettings(t, s, func(v *Settings) {
			v.BackgroundSupervisor = legacyBG
			v.BackgroundSupervisorMachineID = "server"
		})
		if !s.backgroundSupervises(ctx, legacyBG, todoNow(s, todo.ID)) {
			t.Fatal("expected opted-in background supervisor to supervise unled task before hot-disable")
		}

		// Hot-disable immediately revokes authority.
		s.background.enabled.Store(false)
		if s.backgroundSupervises(ctx, legacyBG, todoNow(s, todo.ID)) {
			t.Fatal("disabled legacy BG must immediately lose backgroundSupervises permission")
		}
		if _, err := runJSON(t, s, legacyBG, "task_review", map[string]any{
			"todo_id": todo.ID, "verdict": reviewCancelled, "note": "unauthorized cancel",
		}); err == nil {
			t.Fatal("disabled legacy BG must be refused when trying to cancel a task")
		}
		if todoNow(s, todo.ID).DoneAt != nil {
			t.Fatal("task must remain open after refused cancel from disabled BG")
		}
	})

	t.Run("env_rollback_then_hot_disable_via_setting", func(t *testing.T) {
		t.Setenv(envResidentBackgroundSupervisor, "1")
		s, _, todo := newSupervisedService(t)
		s.noBackground = false
		legacyBG := "bg_env_on"
		setSettings(t, s, func(v *Settings) {
			v.BackgroundSupervisor = legacyBG
			v.BackgroundSupervisorMachineID = "server"
		})
		if !s.backgroundOn(s.settings(ctx)) || !s.backgroundSupervises(ctx, legacyBG, todoNow(s, todo.ID)) {
			t.Fatal("expected emergency env toggle to enable background supervisor before hot-disable")
		}

		// Hot-disable via assistant.main_supervises_own_tasks without restarting the process.
		on := true
		setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &on })
		if s.backgroundOn(s.settings(ctx)) {
			t.Fatal("setting MainSupervisesOwnTasks=true must immediately hot-disable backgroundOn")
		}
		if s.backgroundSupervises(ctx, legacyBG, todoNow(s, todo.ID)) {
			t.Fatal("setting MainSupervisesOwnTasks=true must immediately revoke backgroundSupervises")
		}
		if _, err := runJSON(t, s, legacyBG, "task_review", map[string]any{
			"todo_id": todo.ID, "verdict": reviewCancelled, "note": "unauthorized cancel after hot-disable",
		}); err == nil {
			t.Fatal("legacy BG must be refused after hot-disable via MainSupervisesOwnTasks")
		}
	})
}

// TestBackgroundDecommissionD3_EmptyMainPreservesLegacyQueue verifies blind-review finding D3:
// while cfg.Main is empty, backgroundStranded, backgroundLost, and drainRelays must NEVER delete or drop messages
// queued on a legacy background supervisor; once cfg.Main becomes available, rescue delivers them intact.
func TestBackgroundDecommissionD3_EmptyMainPreservesLegacyQueue(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	s.noBackground = false
	ctx := context.Background()
	legacyBG := "bg_no_main"
	f.known[legacyBG] = true
	setSettings(t, s, func(v *Settings) {
		v.Main = ""
		v.BackgroundSupervisor = legacyBG
		v.BackgroundSupervisorMachineID = "server"
	})
	s.queueRelay(legacyBG, relayMsg{
		From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "must not drop without main", At: time.Now().UTC(),
	})

	s.backgroundStranded(ctx)
	s.backgroundLost(ctx, legacyBG, "", testWeb)
	s.drainRelays("server", []proto.Session{{
		SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle,
	}})

	if got := s.queuedFor(legacyBG); got != 1 {
		t.Fatalf("queue must be preserved when Main is empty, got %d", got)
	}
	if got := f.noticesTo(legacyBG); len(got) != 0 {
		t.Fatalf("legacy BG must not be woken while Main is empty, got %q", got)
	}

	// Once Main is configured and idle, rescue moves the preserved message to Main.
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	s.backgroundStranded(ctx)
	waitFor(t, "preserved message rescued once main exists", func() bool {
		return strings.Contains(strings.Join(f.noticesTo("conv1"), "\n"), "must not drop without main")
	})
	if got := s.queuedFor(legacyBG); got != 0 {
		t.Fatalf("legacy BG queue should drain to 0 after rescue to Main, got %d", got)
	}
}

// TestBackgroundDecommissionPreservesDeterministicSupervisionFlow verifies that after decommissioning the resident
// background supervisor LLM, deterministic supervision (turn-end judgement, digest delivery to Main, and Main review
// closure) works end-to-end without creating any background supervisor conversation.
func TestBackgroundDecommissionPreservesDeterministicSupervisionFlow(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	s.noBackground = false
	ctx := context.Background()

	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "已完成并补齐测试", 0)

	waitFor(t, "main conversation receives supervision digest", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if got := s.settings(ctx).BackgroundSupervisor; got != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("unexpected background supervisor created: bg=%q starts=%d", got, len(conversationStarts(f)))
	}
	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": reviewAccepted, "note": "已验收",
		"checks": completeReviewChecks(todoNow(s, todo.ID)),
	}); err != nil {
		t.Fatalf("main accept failed: %v", err)
	}
	if todoNow(s, todo.ID).DoneAt == nil {
		t.Fatal("expected task to be closed after main review acceptance")
	}
}

// TestBackgroundDecommissionD2_WorkerTaskReviewRefusedAfterHotDisable verifies blind-review Must-Fix 1:
// in a Main -> task leader -> worker hierarchy, hot-disabling the resident background supervisor must immediately
// revoke mayReviewForLeader so the old background supervisor cannot cancel or accept the worker task.
func TestBackgroundDecommissionD2_WorkerTaskReviewRefusedAfterHotDisable(t *testing.T) {
	s, _, worker := newSupervisedService(t)
	enableResidentBackgroundForTest(s)
	ctx := context.Background()

	legacyBG := "bg_worker_revoke"
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = legacyBG
		v.BackgroundSupervisorMachineID = "server"
	})

	leader := Todo{
		ID:          "todo_task_leader_d2",
		Title:       "Lead rollout",
		Origin:      "conv1",
		Agents:      []TodoAgent{{MachineID: "box", SessionID: "leader1", Source: sourceLeader}},
		Supervision: &Supervision{Supervisor: "conv1"},
	}
	putTodo(s, leader)
	worker.Origin = leaderRef("box", "leader1")
	worker.Supervision.Supervisor = worker.Origin
	putTodo(s, worker)

	if !s.mayReviewForLeader(ctx, legacyBG, todoNow(s, worker.ID)) {
		t.Fatal("expected opted-in background supervisor to have mayReviewForLeader before hot-disable")
	}

	// Hot-disable immediately revokes mayReviewForLeader for the legacy background supervisor.
	s.background.enabled.Store(false)
	if s.mayReviewForLeader(ctx, legacyBG, todoNow(s, worker.ID)) {
		t.Fatal("disabled legacy BG must immediately lose mayReviewForLeader permission")
	}
	if !s.mayReviewForLeader(ctx, "conv1", todoNow(s, worker.ID)) {
		t.Fatal("main conversation must retain mayReviewForLeader permission")
	}
	if _, err := runJSON(t, s, legacyBG, "task_review", map[string]any{
		"todo_id": worker.ID, "verdict": reviewCancelled, "note": "unauthorized worker cancel",
	}); err == nil {
		t.Fatal("disabled legacy BG must be refused when reviewing/cancelling a worker task")
	}
	got := todoNow(s, worker.ID)
	if got.DoneAt != nil || got.Cancelled() {
		t.Fatalf("worker task must remain open after refused review from disabled BG: doneAt=%v cancelled=%v", got.DoneAt, got.Cancelled())
	}
}

// TestBackgroundDecommission_ScheduledTaskSkipsDisabledBG verifies blind-review Must-Fix 2:
// scheduled follow-ups or repeating tasks bound to a disabled legacy background supervisor session must be skipped
// (never waking the legacy BG via DeviceAssistantSend and never spawning a new orphan session).
func TestBackgroundDecommission_ScheduledTaskSkipsDisabledBG(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	s.noBackground = false
	legacyBG := "bg_sched_legacy"
	f.known[legacyBG] = true
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = legacyBG
		v.BackgroundSupervisorMachineID = "server"
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)

	now := time.Now()
	for _, tc := range []struct {
		name string
		task Task
	}{
		{
			name: "followup_bound_session",
			task: Task{
				ID: "fu_bg_legacy", Title: "Check task again", Prompt: "Follow up on task",
				Repeat: repeatOnce, MachineID: "server", SessionID: legacyBG, Enabled: true,
			},
		},
		{
			name: "repeating_bound_session",
			task: Task{
				ID: "rt_bg_legacy", Title: "Periodic bg check", Prompt: "Periodic check",
				Repeat: repeatDaily, MachineID: "server", SessionID: legacyBG, Enabled: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startsBefore := len(conversationStarts(f))
			sess, err := s.runTask(tc.task, now, now, false, false)
			if !errors.Is(err, errBackgroundSupervisorDisabled) {
				t.Fatalf("runTask err = %v, want %v", err, errBackgroundSupervisorDisabled)
			}
			if sess.SessionID != "" {
				t.Fatalf("skipped run returned session %+v", sess)
			}
			if got := f.noticesTo(legacyBG); len(got) != 0 {
				t.Fatalf("scheduled task must NEVER wake disabled legacy BG, got %q", got)
			}
			if len(conversationStarts(f)) != startsBefore {
				t.Fatalf("skipped scheduled task must not spawn a new session: %d -> %d", startsBefore, len(conversationStarts(f)))
			}
			if run := lastRunOf(t, s, tc.task.ID); run.Status != runSkipped || run.SessionID != legacyBG {
				t.Fatalf("expected skipped run record for %s, got %+v", legacyBG, run)
			}
		})
	}

	// Regression: even when another Push="asked" task has RunSessionID=legacyBG (so quietConversation returns true
	// and would otherwise clear t.SessionID before the late dispatch check), a one-off Push="" follow-up bound to
	// legacyBG must still be skipped as runSkipped without spawning a new conversation.
	t.Run("quiet_conversation_followup_bound_session", func(t *testing.T) {
		ctx := context.Background()
		followup := Task{
			ID: "fu_quiet_bg_legacy", Title: "One-off follow-up on quiet legacy BG", Prompt: "Follow up",
			Repeat: repeatOnce, Push: "", MachineID: "server", SessionID: legacyBG, RunSessionID: "", Enabled: true,
		}
		setTasks(s,
			Task{
				ID: "rt_quiet_bg", Title: "Quiet watcher", Prompt: "Watch quietly",
				Repeat: repeatDaily, Push: "asked", MachineID: "server", RunMachineID: "server", RunSessionID: legacyBG, Enabled: true,
			},
			followup,
		)
		if !s.quietConversation(ctx, legacyBG) {
			t.Fatal("fixture precondition failed: expected quietConversation(legacyBG) == true")
		}
		startsBefore := len(conversationStarts(f))
		sess, err := s.runTask(followup, now, now, false, false)
		if !errors.Is(err, errBackgroundSupervisorDisabled) {
			t.Fatalf("runTask err = %v, want %v", err, errBackgroundSupervisorDisabled)
		}
		if sess.SessionID != "" {
			t.Fatalf("skipped run returned session %+v", sess)
		}
		if got := f.noticesTo(legacyBG); len(got) != 0 {
			t.Fatalf("scheduled task must NEVER wake disabled legacy BG, got %q", got)
		}
		if len(conversationStarts(f)) != startsBefore {
			t.Fatalf("quietConversation must not bypass skip and spawn a new session: %d -> %d", startsBefore, len(conversationStarts(f)))
		}
		if run := lastRunOf(t, s, followup.ID); run.Status != runSkipped || run.SessionID != legacyBG {
			t.Fatalf("expected skipped run record for %s, got %+v", legacyBG, run)
		}
	})
}

// TestBackgroundDecommission_RescuedSuperviseNotOverwrittenByLaterDigests verifies blind-review Must-Fix 3:
// when a persisted supervision message A is rescued from a disabled legacy BG queue to Main while Main is busy,
// subsequent digests B and C arriving while Main stays busy must merge B+C without overwriting rescued message A.
func TestBackgroundDecommission_RescuedSuperviseNotOverwrittenByLaterDigests(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	s.noBackground = false
	ctx := context.Background()

	legacyBG := "bg_rescue_preserve"
	f.known[legacyBG] = true
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = legacyBG
		v.BackgroundSupervisorMachineID = "server"
	})
	// Main is busy (StatusWorking) throughout the rescue and subsequent digests B and C.
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)

	// 1. Seed persisted message A on legacy BG (with supervise.queued[legacyBG] empty, as after hub restart).
	const rescuedText = "RESCUED_DIGEST_A_MUST_SURVIVE"
	s.queueRelay(legacyBG, relayMsg{
		From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: rescuedText, At: time.Now().UTC().Add(-2 * time.Minute),
	})
	s.backgroundStranded(ctx)

	if got := s.queuedFor(legacyBG); got != 0 {
		t.Fatalf("legacy BG queue = %d, want 0 after rescue", got)
	}
	if got := s.queuedFor("conv1"); got != 1 {
		t.Fatalf("main queue = %d, want 1 (rescued A)", got)
	}

	// 2. While Main is still busy, digest B arrives and queues behind A.
	now := time.Now()
	sigB := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-B", Machine: "box", Session: "s1", Detail: "SIGNAL_B_DETAIL", At: now}
	if !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{sigB}, testWeb, now, time.Time{}) {
		t.Fatal("deliverDigest for signal B failed")
	}
	// 3. While Main is still busy, digest C arrives and triggers replaceQueuedSupervise to merge B+C.
	sigC := superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "report-C", Report: "blocked", Machine: "box", Session: "s1", Detail: "SIGNAL_C_DETAIL", At: now.Add(time.Second)}
	if !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{sigC}, testWeb, now.Add(time.Second), now) {
		t.Fatal("deliverDigest for signal C failed")
	}

	// Verify Main's queue has 2 distinct messages: q[0] is untouched rescued A, q[1] is merged B+C.
	s.relays.mu.Lock()
	q := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
	s.relays.mu.Unlock()
	if len(q) != 2 {
		t.Fatalf("main queue len = %d, want 2 (rescued A + merged B/C); queue=%+v", len(q), q)
	}
	if !q[0].Rescued || !strings.Contains(q[0].Text, rescuedText) {
		t.Fatalf("q[0] lost rescued message A: rescued=%v text=%q", q[0].Rescued, q[0].Text)
	}
	if q[1].Rescued || !strings.Contains(q[1].Text, "signal=idle") || !strings.Contains(q[1].Text, "SIGNAL_C_DETAIL") {
		t.Fatalf("q[1] did not merge B+C cleanly: rescued=%v text=%q", q[1].Rescued, q[1].Text)
	}

	// 4. When Main becomes idle, draining delivers both queued messages (priority order may deliver urgent B+C before A),
	// preserving rescued A intact and never waking legacyBG.
	idleMain := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", idleMain, proto.Session{SessionID: legacyBG, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.drainRelays("server", []proto.Session{idleMain})
	waitFor(t, "first queued digest delivered to main", func() bool { return len(f.noticesTo("conv1")) >= 1 })
	s.drainRelays("server", []proto.Session{idleMain})
	waitFor(t, "both rescued A and merged B+C delivered to main", func() bool {
		joined := strings.Join(f.noticesTo("conv1"), "\n")
		return strings.Contains(joined, rescuedText) &&
			strings.Contains(joined, "signal=idle") &&
			strings.Contains(joined, "SIGNAL_C_DETAIL")
	})
	if got := s.queuedFor("conv1"); got != 0 {
		t.Fatalf("main queue should be empty after draining both digests, got %d", got)
	}
	if got := f.noticesTo(legacyBG); len(got) != 0 {
		t.Fatalf("legacy BG must never be woken, got %q", got)
	}
}

func TestMainRoutineSupervisionOff(t *testing.T) {
	s, f, task := newSupervisedService(t)
	ctx := context.Background()
	off := false
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &off })
	sampleAt(t, s, 0)
	if s.view(ctx, false).MainSupervisesOwnTasks {
		t.Fatal("profile reports routine supervision is on")
	}
	// A completed turn without evidence for every criterion must remain on the list.
	finishTurn(t, s, f, judgeWithChecks("live", false, true))
	waitFor(t, "review signal handled", func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		return s.supervise.sent[task.ID+"|"+sigReview] != ""
	})
	// Wait for dispatch itself, including a possible send or queue, to finish.
	s.supervise.dedupMu.Lock()
	s.supervise.dedupMu.Unlock()
	current := todoNow(s, task.ID)
	if current.Supervision.State != reviewPending || current.DoneAt != nil || current.Supervision.PendingSince == nil {
		t.Fatalf("expected a reviewable open task, got %+v", current.Supervision)
	}
	if sent := f.noticesTo("conv1"); len(sent) != 0 || s.queuedFor("conv1") != 0 {
		t.Fatalf("ordinary review woke or queued main: %v", sent)
	}
	// A worker can still report a genuine blocker; a simultaneous delivery report
	// must not be folded into the exception.
	at := time.Now().Add(-time.Minute)
	for _, kind := range []string{upReportDone, upReportBlocked} {
		s.signal(superviseSignal{Todo: task.ID, Kind: sigReport, Report: kind, Key: kind, Detail: "test-report-" + kind, At: at})
	}
	waitFor(t, "blocked report on main", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if msg := f.noticesTo("conv1")[0]; !strings.Contains(msg, "test-report-blocked") || strings.Contains(msg, "signal=review") || strings.Contains(msg, "test-report-done") {
		t.Fatalf("unexpected mixed digest: %s", msg)
	}
}

func TestRoutineReviewExceptions(t *testing.T) {
	s, _, task := newSupervisedService(t)
	for _, tt := range []struct {
		name    string
		round   int
		review  *AutoReview
		routine bool
	}{
		{"ordinary", 0, nil, true},
		{"clean review", 0, &AutoReview{State: autoClean}, true},
		{"review failed", 0, &AutoReview{State: autoFailed}, false},
		{"blocking findings", 1, &AutoReview{Round: 1, State: autoBlocking}, false},
		{"old findings", 1, &AutoReview{State: autoBlocking}, true},
		{"rework limit", maxReworkRounds, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
				v.Round, v.AutoReview = tt.round, tt.review
				return true
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := s.routineTaskUpdate(superviseSignal{Kind: sigReview, Todo: task.ID}); got != tt.routine {
				t.Fatalf("routine = %t, want %t", got, tt.routine)
			}
		})
	}
}
