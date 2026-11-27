package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func bgAcceptSetup(t *testing.T) (*Service, *fakeHub, Todo, string, func() []string) {
	t.Helper()
	s, f, todo := newBackgroundService(t)
	var mu sync.Mutex
	var cards []string
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready: true, Enabled: true, Owner: "ou_me", PublicURL: "https://hub.example.com",
			Features: FeishuFeatures{Main: true, Cards: true, Reports: true, OnlyConclusions: true},
		}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m struct {
			Card string `json:"card"`
		}
		_ = json.Unmarshal(p, &m)
		mu.Lock()
		cards = append(cards, m.Card)
		mu.Unlock()
		return map[string]any{"message_id": "om_card_1"}, nil
	})
	f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "做完了，PR https://github.com/o/r/pull/42 已合并", 0)
	bg := backgroundID(t, s)
	listBackground(t, s, f, bg)
	waitFor(t, "the background supervisor's message", func() bool { return len(f.noticesTo(bg)) == 1 })
	return s, f, todo, bg, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), cards...)
	}
}

func TestBackgroundAcceptedConclusionDeliveredToMainChat(t *testing.T) {
	s, f, todo, bg, cards := bgAcceptSetup(t)
	ctx := context.Background()

	res, err := runJSON(t, s, bg, "task_review", map[string]any{
		"todo_id": todo.ID,
		"verdict": reviewAccepted,
		"reason":  "已合并 PR 并通过全部单测",
		"link":    "https://github.com/o/r/pull/42",
		"note":    "第一行总结\n第二行详细长文不应进入主对话消息\n第三行验收细节",
		"checks":  completeReviewChecks(todoNow(s, todo.ID)),
	})
	if err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("task_review accepted: %s %v", res, err)
	}

	// Background supervision remains enabled.
	if !s.backgroundOn(s.settings(ctx)) {
		t.Fatal("background supervisor should stay enabled")
	}
	// Lark conclusion card still goes out once.
	if gotCards := cards(); len(gotCards) != 1 {
		t.Fatalf("expected 1 Lark conclusion card, got %d", len(gotCards))
	}

	// Main chat gets exactly 1 concise conclusion message (<= 5 lines, no criteria checklist / long note).
	got := f.noticesTo("conv1")
	if len(got) != 1 {
		t.Fatalf("expected 1 message to main chat, got %d: %q", len(got), got)
	}
	msg := got[0]
	lines := strings.Split(strings.TrimSpace(msg), "\n")
	if len(lines) > 5 {
		t.Fatalf("main chat conclusion has %d lines (> 5):\n%s", len(lines), msg)
	}
	for _, want := range []string{
		"🔔 任务「" + todo.Title + "」已完成",
		"结论：已合并 PR 并通过全部单测",
		"链接：https://github.com/o/r/pull/42",
		"任务：https://hub.example.com/todos/" + todo.ID,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("main chat conclusion missing %q:\n%s", want, msg)
		}
	}
	for _, unwanted := range []string{"第二行详细长文", "第三行验收细节", "已通过检查", "来自对话"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("main chat conclusion should not contain %q:\n%s", unwanted, msg)
		}
	}

	// Recognized as Persona-injected task notice with nil MessageSource (never folded by main_background_folded).
	in := prompts.ParseInjected(msg)
	if in == nil || in.Kind != proto.InjectedTaskNotice || in.State != "done" || in.Title != todo.Title {
		t.Fatalf("ParseInjected = %+v\n%s", in, msg)
	}
	if src := proto.SourceFromInjected(in); src != nil {
		t.Fatalf("conclusion must not map to a folded background source: %+v", src)
	}

	// Verify DeviceAssistantSend payload has nil message_source and hold_pushes=false, and reportTurn was not set.
	f.mu.Lock()
	var mainSend map[string]any
	for _, p := range f.sends {
		if p["session_id"] == "conv1" {
			mainSend = p
		}
	}
	f.mu.Unlock()
	if mainSend == nil {
		t.Fatal("missing DeviceAssistantSend to main chat")
	}
	if mainSend["message_source"] != nil {
		t.Fatalf("expected nil message_source so main_background_folded does not fold it, got %#v", mainSend["message_source"])
	}
	if mainSend[holdPushesParam] == true {
		t.Fatal("conclusion delivery must not hold pushes on main chat")
	}
	if s.reportTurn("conv1", time.Now()) {
		t.Fatal("conclusion delivery must not arm noteReportTurn (no duplicate push)")
	}
}

func TestBackgroundAcceptedCannotDeliveredToMainChat(t *testing.T) {
	s, f, todo, bg, _ := bgAcceptSetup(t)
	res, err := runJSON(t, s, bg, "task_review", map[string]any{
		"todo_id": todo.ID,
		"verdict": reviewAccepted,
		"outcome": outcomeCannot,
		"reason":  "第三方接口未开放，无法拉取数据",
	})
	if err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("task_review cannot: %s %v", res, err)
	}
	got := f.noticesTo("conv1")
	if len(got) != 1 {
		t.Fatalf("expected 1 message to main chat, got %d: %q", len(got), got)
	}
	msg := got[0]
	if lines := strings.Split(strings.TrimSpace(msg), "\n"); len(lines) > 5 {
		t.Fatalf("conclusion has %d lines (> 5):\n%s", len(lines), msg)
	}
	for _, want := range []string{"🔔 任务「" + todo.Title + "」无法完成", "结论：第三方接口未开放，无法拉取数据"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in:\n%s", want, msg)
		}
	}
	if in := prompts.ParseInjected(msg); in == nil || in.Kind != proto.InjectedTaskNotice || in.State != "cannot" {
		t.Fatalf("ParseInjected = %+v", in)
	}
}

func TestConclusionToMainChatAtMostOncePerTask(t *testing.T) {
	s, f, todo, bg, _ := bgAcceptSetup(t)
	ctx := context.Background()

	args := map[string]any{
		"todo_id": todo.ID,
		"verdict": reviewAccepted,
		"reason":  "首次验收通过",
		"checks":  completeReviewChecks(todoNow(s, todo.ID)),
	}
	if _, err := runJSON(t, s, bg, "task_review", args); err != nil {
		t.Fatalf("first accept: %v", err)
	}
	if len(f.noticesTo("conv1")) != 1 {
		t.Fatalf("after first accept: got %d notices", len(f.noticesTo("conv1")))
	}

	// Second accept on already-closed task does not deliver again.
	if _, err := runJSON(t, s, bg, "task_review", args); err != nil {
		t.Fatalf("second accept: %v", err)
	}
	if len(f.noticesTo("conv1")) != 1 {
		t.Fatalf("after repeat accept: got %d notices, want 1", len(f.noticesTo("conv1")))
	}

	// Even if reopened and accepted again, the same task still only delivers once.
	if err := s.reopenTodo(ctx, todo.ID); err != nil {
		t.Fatalf("reopen todo: %v", err)
	}
	if _, err := runJSON(t, s, bg, "task_review", map[string]any{
		"todo_id": todo.ID,
		"verdict": reviewAccepted,
		"reason":  "二次验收通过",
		"checks":  completeReviewChecks(todoNow(s, todo.ID)),
	}); err != nil {
		t.Fatalf("re-accept after reopen: %v", err)
	}
	if len(f.noticesTo("conv1")) != 1 {
		t.Fatalf("after reopen + accept: got %d notices, want 1", len(f.noticesTo("conv1")))
	}
}

func TestConclusionToMainChatSkipsLeaderMainSelfSideAndManual(t *testing.T) {
	t.Run("leader owned task", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Leaders = []string{"lead1"}; return nil }); err != nil {
			t.Fatal(err)
		}
		// Task originated from main but assigned to leader lead1.
		leaderTodo, err := s.newTodo(ctx, "主管负责的任务", "", "conv1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, leaderTodo.ID, "lead1", []string{"测试通过"}, 0)
		if _, err := runJSON(t, s, "lead1", "task_review", map[string]any{
			"todo_id": leaderTodo.ID,
			"verdict": reviewAccepted,
			"reason":  "主管已验收",
			"checks":  completeReviewChecks(todoNow(s, leaderTodo.ID)),
		}); err != nil {
			t.Fatalf("leader accept: %v", err)
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("leader-owned task must not notify main chat: %q", got)
		}
	})

	t.Run("main conversation reviews its own task", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"reason":  "主对话自己验收",
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
		}); err != nil {
			t.Fatalf("main self accept: %v", err)
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("main self-review must not echo back to main chat: %q", got)
		}
	})

	t.Run("side conversation reviews its own task", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		sideTodo, err := s.newTodo(ctx, "侧边对话任务", "", "side1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, sideTodo.ID, "side1", []string{"完成"}, 0)
		if _, err := runJSON(t, s, "side1", "task_review", map[string]any{
			"todo_id": sideTodo.ID,
			"verdict": reviewAccepted,
			"reason":  "侧边对话已验收",
			"checks":  completeReviewChecks(todoNow(s, sideTodo.ID)),
		}); err != nil {
			t.Fatalf("side accept: %v", err)
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("side-conversation task must not notify main chat: %q", got)
		}
	})

	t.Run("manual todo never notifies main chat", func(t *testing.T) {
		s, f, _, bg, _ := bgAcceptSetup(t)
		ctx := context.Background()
		manual, err := s.newTodo(ctx, "手动待办", "", "", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if s.deliverConclusionToMain(ctx, bg, manual, Supervision{}, conclusionInput{Outcome: outcomeDone, Reason: "完成"}) {
			t.Fatal("manual todo should not deliver conclusion to main chat")
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("manual todo notified main chat: %q", got)
		}
	})

	t.Run("cancelled does not deliver conclusion", func(t *testing.T) {
		s, f, todo, bg, _ := bgAcceptSetup(t)
		if _, err := runJSON(t, s, bg, "task_review", map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewCancelled,
			"note":    "不做了",
		}); err != nil {
			t.Fatalf("cancel: %v", err)
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("cancelled task must not deliver conclusion to main chat: %q", got)
		}
	})
}

func TestConclusionToMainChatQueuesWhenMainBusy(t *testing.T) {
	s, f, todo, bg, _ := bgAcceptSetup(t)
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: bg, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	if _, err := runJSON(t, s, bg, "task_review", map[string]any{
		"todo_id": todo.ID,
		"verdict": reviewAccepted,
		"reason":  "忙时先排队",
		"checks":  completeReviewChecks(todoNow(s, todo.ID)),
	}); err != nil {
		t.Fatalf("accept while main busy: %v", err)
	}
	if len(f.noticesTo("conv1")) != 0 {
		t.Fatalf("expected queued while main working, got immediate sends: %q", f.noticesTo("conv1"))
	}
	if s.queuedFor("conv1") != 1 {
		t.Fatalf("queuedFor(conv1) = %d, want 1", s.queuedFor("conv1"))
	}
	// Once main becomes idle, drainRelays delivers it.
	idle := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: bg, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	}
	f.setSessions("server", idle...)
	s.drainRelays("server", idle)
	waitFor(t, "queued conclusion delivered to main", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if !strings.Contains(f.noticesTo("conv1")[0], "忙时先排队") {
		t.Fatalf("delivered message mismatch: %q", f.noticesTo("conv1")[0])
	}
}
