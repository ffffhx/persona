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
		"🔔 「主对话」· 任务「" + todo.Title + "」已完成",
		"结论：已合并 PR 并通过全部单测",
		"链接：https://github.com/o/r/pull/42",
		"任务：https://hub.example.com/todos/" + todo.ID,
		"后台督办已验收",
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
	if in == nil || in.Kind != proto.InjectedTaskNotice || in.State != "done" || in.Title != todo.Title ||
		in.Line != "「主对话」· 任务「"+todo.Title+"」已完成" {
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
	for _, want := range []string{"🔔 「主对话」· 任务「" + todo.Title + "」无法完成", "结论：第三方接口未开放，无法拉取数据"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in:\n%s", want, msg)
		}
	}
	if in := prompts.ParseInjected(msg); in == nil || in.Kind != proto.InjectedTaskNotice || in.State != "cannot" || in.Title != todo.Title {
		t.Fatalf("ParseInjected = %+v", in)
	}
}

func TestBackgroundOriginatedTaskConclusionDeliveredToMainChat(t *testing.T) {
	s, f, _, bg, _ := bgAcceptSetup(t)
	ctx := context.Background()
	bgTodo, err := s.newTodo(ctx, "清理过期缓存", "", bg, "", true)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, bgTodo.ID, "conv1", []string{"缓存清理完成"}, 0)
	if _, err := runJSON(t, s, bg, "task_review", map[string]any{
		"todo_id": bgTodo.ID,
		"verdict": reviewAccepted,
		"reason":  "已清理 3.2 GB 过期缓存",
		"checks":  completeReviewChecks(todoNow(s, bgTodo.ID)),
	}); err != nil {
		t.Fatalf("bg accept: %v", err)
	}
	got := f.noticesTo("conv1")
	if len(got) != 1 {
		t.Fatalf("expected 1 message to main chat, got %d: %q", len(got), got)
	}
	msg := got[0]
	if lines := strings.Split(strings.TrimSpace(msg), "\n"); len(lines) > 5 {
		t.Fatalf("conclusion has %d lines (> 5):\n%s", len(lines), msg)
	}
	for _, want := range []string{"🔔 「后台督办」· 任务「清理过期缓存」已完成", "结论：已清理 3.2 GB 过期缓存"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in:\n%s", want, msg)
		}
	}
}

func registerLeader(t *testing.T, s *Service, ctx context.Context, id, name string) {
	t.Helper()
	if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Leaders = []string{id}; return nil }); err != nil {
		t.Fatal(err)
	}
	s.directionsSync(ctx)
	if name != "" {
		if err := s.setDirectionName(ctx, id, name, directionByUser); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLeaderAcceptedConclusionDeliveredToMainChat(t *testing.T) {
	t.Run("leader dispatched task with named direction and dedup", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		registerLeader(t, s, ctx, "lead1", "Persona 本体维护")
		leaderTodo, err := s.newTodo(ctx, "修复主对话结论回流", "", "lead1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, leaderTodo.ID, "lead1", []string{"单测通过"}, 0)

		args := map[string]any{
			"todo_id": leaderTodo.ID,
			"verdict": reviewAccepted,
			"reason":  "已上线并完成全量回归",
			"link":    "https://github.com/o/r/pull/88",
			"checks":  completeReviewChecks(todoNow(s, leaderTodo.ID)),
		}
		if _, err := runJSON(t, s, "lead1", "task_review", args); err != nil {
			t.Fatalf("leader accept: %v", err)
		}

		got := f.noticesTo("conv1")
		if len(got) != 1 {
			t.Fatalf("expected 1 conclusion to main chat, got %d: %q", len(got), got)
		}
		msg := got[0]
		if lines := strings.Split(strings.TrimSpace(msg), "\n"); len(lines) > 5 {
			t.Fatalf("leader conclusion has %d lines (> 5):\n%s", len(lines), msg)
		}
		for _, want := range []string{
			"🔔 「Persona 本体维护」· 任务「修复主对话结论回流」已完成",
			"结论：已上线并完成全量回归",
			"链接：https://github.com/o/r/pull/88",
			"主管「Persona 本体维护」已验收",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("leader conclusion missing %q:\n%s", want, msg)
			}
		}
		in := prompts.ParseInjected(msg)
		if in == nil || in.Kind != proto.InjectedTaskNotice || in.State != "done" || in.Title != leaderTodo.Title ||
			in.Line != "「Persona 本体维护」· 任务「修复主对话结论回流」已完成" {
			t.Fatalf("ParseInjected = %+v\n%s", in, msg)
		}
		if src := proto.SourceFromInjected(in); src != nil {
			t.Fatalf("leader conclusion must not become folded background source: %+v", src)
		}
		if s.reportTurn("conv1", time.Now()) {
			t.Fatal("leader conclusion must not arm noteReportTurn (no duplicate push)")
		}
		f.mu.Lock()
		var mainSend map[string]any
		for _, p := range f.sends {
			if p["session_id"] == "conv1" {
				mainSend = p
			}
		}
		f.mu.Unlock()
		if mainSend == nil || mainSend["message_source"] != nil || mainSend[holdPushesParam] == true {
			t.Fatalf("unexpected main send payload: %#v", mainSend)
		}

		// Repeat accept and reopen + re-accept must not deliver a second time.
		if _, err := runJSON(t, s, "lead1", "task_review", args); err != nil {
			t.Fatalf("repeat accept: %v", err)
		}
		if err := s.reopenTodo(ctx, leaderTodo.ID); err != nil {
			t.Fatalf("reopen: %v", err)
		}
		if _, err := runJSON(t, s, "lead1", "task_review", map[string]any{
			"todo_id": leaderTodo.ID,
			"verdict": reviewAccepted,
			"reason":  "二次验收",
			"checks":  completeReviewChecks(todoNow(s, leaderTodo.ID)),
		}); err != nil {
			t.Fatalf("re-accept after reopen: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("expected at most 1 conclusion per leader task, got %d", len(f.noticesTo("conv1")))
		}
	})

	t.Run("main delegated task to leader uses conversation title fallback", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Leaders = []string{"lead2"}; return nil }); err != nil {
			t.Fatal(err)
		}
		s.titleSet("server", "lead2", "1127 | 方向 | 扣子空间", titleByAssistant)
		delegated, err := s.newTodo(ctx, "优化部署流水线", "", "conv1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, delegated.ID, "lead2", []string{"构建通过"}, 0)

		if _, err := runJSON(t, s, "lead2", "task_review", map[string]any{
			"todo_id": delegated.ID,
			"verdict": reviewAccepted,
			"reason":  "流水线耗时缩短 40%",
			"checks":  completeReviewChecks(todoNow(s, delegated.ID)),
		}); err != nil {
			t.Fatalf("leader accept delegated: %v", err)
		}
		got := f.noticesTo("conv1")
		if len(got) != 1 {
			t.Fatalf("expected 1 message to main chat, got %d: %q", len(got), got)
		}
		if !strings.Contains(got[0], "🔔 「扣子空间」· 任务「优化部署流水线」已完成") {
			t.Fatalf("expected direction from title fallback, got:\n%s", got[0])
		}
		if lines := strings.Split(strings.TrimSpace(got[0]), "\n"); len(lines) > 5 {
			t.Fatalf("conclusion has %d lines (> 5):\n%s", len(lines), got[0])
		}
	})

	t.Run("leader accepts cannot outcome", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		registerLeader(t, s, ctx, "lead1", "基础设施")
		todo, err := s.newTodo(ctx, "开通外网白名单", "", "lead1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, todo.ID, "lead1", []string{"开通"}, 0)
		if _, err := runJSON(t, s, "lead1", "task_review", map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"outcome": outcomeCannot,
			"reason":  "安全策略不允许开放",
		}); err != nil {
			t.Fatalf("leader accept cannot: %v", err)
		}
		got := f.noticesTo("conv1")
		if len(got) != 1 || !strings.Contains(got[0], "🔔 「基础设施」· 任务「开通外网白名单」无法完成") {
			t.Fatalf("unexpected cannot message: %q", got)
		}
	})

	t.Run("leader conclusion queues when main busy", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		registerLeader(t, s, ctx, "lead1", "Persona 本体维护")
		todo, err := s.newTodo(ctx, "并发排队验证", "", "lead1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, todo.ID, "lead1", []string{"完成"}, 0)

		if _, err := runJSON(t, s, "lead1", "task_review", map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"reason":  "主管验收后主对话忙先排队",
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
		}); err != nil {
			t.Fatalf("leader accept while main busy: %v", err)
		}
		if len(f.noticesTo("conv1")) != 0 || s.queuedFor("conv1") != 1 {
			t.Fatalf("expected 1 queued message while main busy: sent=%d queued=%d", len(f.noticesTo("conv1")), s.queuedFor("conv1"))
		}
		if q, ok := s.queuedRelays(); !ok || len(q["conv1"]) != 1 || !strings.Contains(q["conv1"][0], "「Persona 本体维护」") {
			t.Fatalf("queued label missing direction: %+v ok=%v", q, ok)
		}
		idle := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		}
		f.setSessions("server", idle...)
		s.drainRelays("server", idle)
		waitFor(t, "queued leader conclusion delivered to main", func() bool { return len(f.noticesTo("conv1")) == 1 })
		if !strings.Contains(f.noticesTo("conv1")[0], "「Persona 本体维护」· 任务「并发排队验证」已完成") {
			t.Fatalf("delivered leader message mismatch: %q", f.noticesTo("conv1")[0])
		}
	})

	t.Run("leader originated task accepted by background keeps direction", func(t *testing.T) {
		s, f, _, bg, _ := bgAcceptSetup(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: bg, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		registerLeader(t, s, ctx, "lead1", "Agent 平台")
		todo, err := s.newTodo(ctx, "回退后台验收的任务", "", "lead1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, todo.ID, "conv1", []string{"完成"}, 0)
		if _, err := runJSON(t, s, bg, "task_review", map[string]any{
			"todo_id": todo.ID,
			"verdict": reviewAccepted,
			"reason":  "后台督办兜底验收通过",
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
		}); err != nil {
			t.Fatalf("bg accept leader-originated: %v", err)
		}
		got := f.noticesTo("conv1")
		if len(got) != 1 {
			t.Fatalf("expected 1 message to main chat, got %d: %q", len(got), got)
		}
		for _, want := range []string{"🔔 「Agent 平台」· 任务「回退后台验收的任务」已完成", "后台督办已验收"} {
			if !strings.Contains(got[0], want) {
				t.Errorf("missing %q in:\n%s", want, got[0])
			}
		}
	})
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

func TestConclusionToMainChatSkipsMainSelfSideManualWorkerAndCancelled(t *testing.T) {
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

	t.Run("main conversation reviews a leader task", func(t *testing.T) {
		s, f, _ := newBackgroundService(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Leaders = []string{"lead1"}; return nil }); err != nil {
			t.Fatal(err)
		}
		leaderTodo, err := s.newTodo(ctx, "主对话代审的主管任务", "", "lead1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, leaderTodo.ID, "lead1", []string{"通过"}, 0)
		if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": leaderTodo.ID,
			"verdict": reviewAccepted,
			"reason":  "主对话自己代审",
			"checks":  completeReviewChecks(todoNow(s, leaderTodo.ID)),
		}); err != nil {
			t.Fatalf("main review of leader task: %v", err)
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("main self-review of leader task must not echo back to main chat: %q", got)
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

	t.Run("side conversation task handed over to background does not notify main chat", func(t *testing.T) {
		s, f, _, bg, _ := bgAcceptSetup(t)
		ctx := context.Background()
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: bg, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		)
		sideTodo, err := s.newTodo(ctx, "侧边移交任务", "", "side1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		// Side conversation went idle and handed supervision over to main/background.
		s.superviseTodo(ctx, sideTodo.ID, "conv1", []string{"完成"}, 0)
		if _, err := runJSON(t, s, bg, "task_review", map[string]any{
			"todo_id": sideTodo.ID,
			"verdict": reviewAccepted,
			"reason":  "后台代审侧边任务",
			"checks":  completeReviewChecks(todoNow(s, sideTodo.ID)),
		}); err != nil {
			t.Fatalf("bg accept handed-over side task: %v", err)
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("handed-over side task must not notify main chat: %q", got)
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

	t.Run("task leader agent worker sub-task never notifies main chat", func(t *testing.T) {
		s, f, _, bg, _ := bgAcceptSetup(t)
		ctx := context.Background()
		leaderTask, err := s.newTodo(ctx, "大型迁移", "", "conv1", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, leaderTask.ID, "conv1", []string{"完成"}, 0)
		if err := s.linkTodoAgentWithSource(ctx, leaderTask.ID, "box", "leader_sess", "大型迁移", "/code/app", "claude", "", sourceLeader, ""); err != nil {
			t.Fatal(err)
		}

		workerTask, err := s.newTodo(ctx, "子模块迁移", "", "box/leader_sess", "", true)
		if err != nil {
			t.Fatal(err)
		}
		s.superviseTodo(ctx, workerTask.ID, "box/leader_sess", []string{"单测通过"}, 0)
		if s.deliverConclusionToMain(ctx, bg, todoNow(s, workerTask.ID), *todoNow(s, workerTask.ID).Supervision, conclusionInput{Outcome: outcomeDone, Reason: "完成"}) {
			t.Fatal("worker sub-task under task leader agent must not deliver conclusion to main chat")
		}
		if got := f.noticesTo("conv1"); len(got) != 0 {
			t.Fatalf("worker sub-task notified main chat: %q", got)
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

func TestSubmittedTaskNotifiesMainWithRoutineSupervisionOff(t *testing.T) {
	for _, busy := range []bool{false, true} {
		name := "idle"
		if busy {
			name = "busy"
		}
		t.Run(name, func(t *testing.T) {
			s, f, task := newSupervisedService(t)
			off := false
			setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &off })
			sampleAt(t, s, 0)
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			if busy {
				main.Status = proto.StatusWorking
			}
			f.setSessions("server", main)
			agent := task.Agents[0]
			ctx := context.Background()
			report := func() {
				t.Helper()
				_, err := s.reportNow(ctx, task, agent.MachineID, agent.SessionID, upReportDone, "修复了登录崩溃", []string{"https://example.org/report/7"}, 0, 0, time.Now())
				if err != nil {
					t.Fatal(err)
				}
			}
			report()
			if busy {
				waitFor(t, "completed task queued", func() bool { return s.queuedFor("conv1") == 1 })
				if n := len(f.noticesTo("conv1")); n != 0 {
					t.Fatalf("interrupted a busy main chat with %d messages", n)
				}
				main.Status = proto.StatusIdle
				f.setSessions("server", main)
				s.drainRelays("server", []proto.Session{main})
			}
			waitFor(t, "one task result in main", func() bool { return len(f.noticesTo("conv1")) == 1 })
			text := f.noticesTo("conv1")[0]
			notice := prompts.ParseInjected(text)
			if notice == nil || notice.Kind != proto.InjectedTaskNotice || notice.State != "submitted" || notice.Title != task.Title {
				t.Fatalf("not a visible completion: %s", text)
			}
			for _, want := range []string{"修复了登录崩溃", "https://example.org/report/7", "已交付"} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q: %s", want, text)
				}
			}
			cur := todoNow(s, task.ID)
			if cur.DoneAt == nil || len(cur.Supervision.Reviews) != 0 || !cur.Supervision.Submission.Told || f.judged != 0 {
				t.Fatalf("submission unexpectedly reviewed or not delivered: %+v", cur.Supervision)
			}
			s.finishTaskSubmission(ctx, cur)
			if len(f.noticesTo("conv1")) != 1 || s.queuedFor("conv1") != 0 {
				t.Fatal("duplicate conclusion")
			}
			cur.Origin = "private-side-chat"
			if s.workerSubmitsToMain(ctx, cur) {
				t.Fatal("side chat result exposed in main")
			}
		})
	}
}
