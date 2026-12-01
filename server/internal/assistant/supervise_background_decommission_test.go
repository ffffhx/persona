package assistant

import (
	"context"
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
		if !s.mainSupervisesOwnTasks(ctx) {
			t.Fatalf("%s: mainSupervisesOwnTasks must be true by default", name)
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
