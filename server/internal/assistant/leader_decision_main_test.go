package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func leaderDecisionSetup(t *testing.T) (*Service, *fakeHub, *fakeQueue, Todo, string) {
	t.Helper()
	s, f, todo := newLeaderService(t)
	q := f.withQueue()
	ctx := context.Background()
	const leadID = "leader-sub-01"
	if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Leaders = []string{leadID}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Supervisor = leadID; return true }); err != nil {
		t.Fatal(err)
	}
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Title: "Persona", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
		proto.Session{SessionID: leadID, MachineID: "server", Title: "你是「AI 订阅与账号」这条线的主管", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
		proto.Session{SessionID: "side-conv-01", MachineID: "server", Title: "临时讨论", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
	)
	s.directionsSync(ctx)
	if _, err := runJSON(t, s, "conv1", "direction_name", map[string]any{"id": leadID, "name": "AI 订阅与账号"}); err != nil {
		t.Fatalf("direction_name: %v", err)
	}
	return s, f, q, todo, leadID
}

func TestLeaderAskUserWaitFalseRelaysToMainAndCanBeAnsweredFromMain(t *testing.T) {
	s, f, q, _, leadID := leaderDecisionSetup(t)
	waitFalse := false
	res, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "我的手机号要不要改名？",
			"options": []map[string]string{
				{"label": "改名", "description": "改成工作备用号"},
				{"label": "不改", "description": "保持原样"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("leader ask_user wait=false: %v", err)
	}
	if !strings.Contains(res, "ix_") {
		t.Fatalf("unexpected ask_user result: %s", res)
	}
	got := f.noticesTo("conv1")
	if len(got) != 1 {
		t.Fatalf("expected 1 relayed message to main, got %d: %q", len(got), got)
	}
	msg := got[0]
	for _, want := range []string{
		"🔔 「AI 订阅与账号」· 待你决定：我的手机号要不要改名？",
		"选项「改名」：改成工作备用号",
		"选项「不改」：保持原样",
		"session_id=" + leadID,
		"interaction_answer",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("relayed message missing %q:\n%s", want, msg)
		}
	}
	in := prompts.ParseInjected(msg)
	if in == nil || in.Kind != proto.InjectedTaskNotice || in.State != "needs" ||
		in.Line != "「AI 订阅与账号」· 待你决定：我的手机号要不要改名？" {
		t.Fatalf("ParseInjected = %+v", in)
	}
	if proto.SourceFromInjected(in) != nil {
		t.Fatal("leader decision must not be folded as supervision source")
	}

	// Find the pending ask_user interaction and verify main conversation can answer it directly!
	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	ix := pending[0]
	q.pending[ix.ID] = ix

	// Non-main side conversation must still be refused.
	if _, err := runJSON(t, s, "side-conv-01", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "assistant conversation") {
		t.Fatalf("side conversation answered leader's ask_user: %v", err)
	}

	// Main conversation answers directly (even with free text if the user wrote custom words!).
	ansOut, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "先不改，下周再看"},
		"reason":  "用户在主对话直接拍板",
	})
	if err != nil || !strings.Contains(ansOut, "我的手机号要不要改名？ → 先不改，下周再看") {
		t.Fatalf("main interaction_answer failed: %q %v", ansOut, err)
	}
	if q.answered[ix.ID]["我的手机号要不要改名？"] != "先不改，下周再看" {
		t.Fatalf("queue recorded answer = %v", q.answered[ix.ID])
	}
}

func TestLeaderAskUserWaitingRelaysToMainAndWakesUpOnMainAnswer(t *testing.T) {
	s, f, _, _, leadID := leaderDecisionSetup(t)

	type askRes struct {
		out string
		err error
	}
	done := make(chan askRes, 1)
	go func() {
		out, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"questions": []map[string]any{{
				"question": "是否续费 Claude Max？",
				"options": []map[string]string{
					{"label": "续费", "description": "下月继续扣款"},
					{"label": "取消", "description": "到期停止"},
				},
			}},
		})
		done <- askRes{out, err}
	}()

	waitFor(t, "main receives waiting ask_user relay", func() bool { return len(f.noticesTo("conv1")) == 1 })
	msg := f.noticesTo("conv1")[0]
	if !strings.Contains(msg, "🔔 「AI 订阅与账号」· 待你决定：是否续费 Claude Max？") {
		t.Fatalf("unexpected relay:\n%s", msg)
	}
	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	ix := pending[0]
	// Direct local fallback resolves s.questions directly when fleet queue has not registered ix yet.
	out, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"是否续费 Claude Max？": "续费"},
	})
	if err != nil || !strings.Contains(out, "是否续费 Claude Max？ → 续费") {
		t.Fatalf("main interaction_answer: %q %v", out, err)
	}
	select {
	case r := <-done:
		if r.err != nil || !strings.Contains(r.out, "是否续费 Claude Max？ → 续费") {
			t.Fatalf("leader ask_user woke up with: %q %v", r.out, r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("leader waiting ask_user did not wake up after main answered")
	}
}

func TestLeaderNeedsUserRelaysToMainAndCanBeDecidedViaTaskDecided(t *testing.T) {
	s, f, _, todo, leadID := leaderDecisionSetup(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "需要你拍板方案", 0)
	waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })

	res, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id":         todo.ID,
		"verdict":         reviewNeedsUser,
		"why_owner":       "priority",
		"reason":          "手机号显示名称是否改名",
		"recommend":       "保持原样",
		"cost_of_waiting": "延后整理通讯录",
		"options": []map[string]string{
			{"label": "保持原样", "leads_to": "不改现有联系人名"},
			{"label": "改为备用号", "leads_to": "同步修改通讯录显示名"},
		},
	})
	if err != nil || !strings.Contains(res, "waits for the user") {
		t.Fatalf("task_review needs_user: %q %v", res, err)
	}
	if !strings.Contains(res, "main conversation has already been notified") {
		t.Fatalf("tool result should tell leader main was already notified: %q", res)
	}

	got := f.noticesTo("conv1")
	if len(got) != 1 {
		t.Fatalf("expected 1 message to main, got %d: %q", len(got), got)
	}
	msg := got[0]
	for _, want := range []string{
		"🔔 「AI 订阅与账号」· 待你决定：手机号显示名称是否改名",
		"任务：「" + todo.Title + "」（" + todo.ID + "）",
		"选项「保持原样」（推荐）：不改现有联系人名",
		"选项「改为备用号」：同步修改通讯录显示名",
		"task_decided",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("needs_user relay missing %q:\n%s", want, msg)
		}
	}

	// Main conversation completes the decision directly in one call via task_decided.
	decOut, err := runJSON(t, s, "conv1", "task_decided", map[string]any{
		"todo_id": todo.ID,
		"option":  "保持原样",
		"said":    "保持原样就行，不用改",
	})
	if err != nil || !strings.Contains(decOut, "Recorded: the owner chose \"保持原样\"") {
		t.Fatalf("main task_decided failed: %q %v", decOut, err)
	}
	if st := todoNow(s, todo.ID).Supervision.State; st == reviewNeedsUser {
		t.Fatalf("task remained needs_user after main task_decided")
	}
}

func TestLeaderDecisionDeduplicatesConversationSendBothDirections(t *testing.T) {
	t.Run("conversation_send first suppresses auto relay of ask_user", func(t *testing.T) {
		s, f, _, _, leadID := leaderDecisionSetup(t)
		if _, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」待你拍板：我的手机号要不要改名？选项：改名 / 不改",
		}); err != nil {
			t.Fatalf("conversation_send: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("expected 1 manual conversation_send to main, got %d", len(f.noticesTo("conv1")))
		}
		waitFalse := false
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait": waitFalse,
			"questions": []map[string]any{{
				"question": "我的手机号要不要改名？",
				"options":  []map[string]string{{"label": "改名"}, {"label": "不改"}},
			}},
		}); err != nil {
			t.Fatalf("ask_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("duplicate auto relay sent after conversation_send: got %d messages: %q", len(f.noticesTo("conv1")), f.noticesTo("conv1"))
		}

		// A completely different question from the same leader IS still relayed.
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait": waitFalse,
			"questions": []map[string]any{{
				"question": "ChatGPT Team 席位下个月要不要减掉一个？",
				"options":  []map[string]string{{"label": "减掉一个"}, {"label": "保留全部"}},
			}},
		}); err != nil {
			t.Fatalf("unrelated ask_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 2 {
			t.Fatalf("unrelated question should have been relayed, got %d messages", len(f.noticesTo("conv1")))
		}
	})

	t.Run("ask_user or needs_user first deduplicates follow-up conversation_send", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		agentTurn(s, f, proto.StatusWorking, "", 0)
		agentTurn(s, f, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })

		if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
			"todo_id":         todo.ID,
			"verdict":         reviewNeedsUser,
			"why_owner":       "priority",
			"reason":          "先灰度还是直接全量",
			"recommend":       "先灰度 10%",
			"cost_of_waiting": "发布晚一天",
			"options": []map[string]string{
				{"label": "先灰度 10%", "leads_to": "观察一天"},
				{"label": "直接全量", "leads_to": "立刻生效"},
			},
		}); err != nil {
			t.Fatalf("task_review needs_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("expected 1 auto relay to main, got %d", len(f.noticesTo("conv1")))
		}

		// Leader follows old soft rule and sends the same decision via conversation_send -> deduplicated!
		sendOut, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」待你拍板：任务 " + todo.ID + " 先灰度还是直接全量？推荐先灰度 10%。",
		})
		if err != nil {
			t.Fatalf("dedup conversation_send returned error: %v", err)
		}
		if !strings.Contains(sendOut, "deduplicated") {
			t.Fatalf("expected dedup notice, got: %q", sendOut)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("duplicate conversation_send leaked to main: got %d messages", len(f.noticesTo("conv1")))
		}
	})
}

func TestLeaderDecisionNoSpamForProgressNonDecisionAndNonLeader(t *testing.T) {
	s, f, _, todo, leadID := leaderDecisionSetup(t)

	// 1. leader_progress must NOT relay to main.
	if _, err := runJSON(t, s, leadID, "leader_progress", map[string]any{
		"doing": "正在核对 4 个订阅账号的到期时间",
	}); err != nil {
		t.Fatalf("leader_progress: %v", err)
	}

	// 2. task_review rework / parked / cancelled must NOT relay to main.
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "第一轮完成", 0)
	waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": reviewRework, "note": "补单测",
	}); err != nil {
		t.Fatalf("rework: %v", err)
	}
	if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id":    todo.ID,
		"verdict":    reviewParked,
		"reason":     "等外部接口返回",
		"until":      "2h",
		"waiting_on": "external_event",
		"evidence": map[string]any{
			"kind":   "external_event",
			"target": "billing webhook",
			"url":    "https://example.com/webhook/1",
			"wake":   "invoice settlement callback received",
		},
	}); err != nil {
		t.Fatalf("parked: %v", err)
	}

	// 3. Non-leader side conversation ask_user must NOT relay to main.
	waitFalse := false
	if _, err := runJSON(t, s, "side-conv-01", "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "侧边普通对话提问？",
			"options":  []map[string]string{{"label": "A"}, {"label": "B"}},
		}},
	}); err != nil {
		t.Fatalf("side1 ask_user: %v", err)
	}

	// 4. Main conversation's own ask_user must NOT relay back to main.
	if _, err := runJSON(t, s, "conv1", "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "主对话自己问用户？",
			"options":  []map[string]string{{"label": "好"}, {"label": "不好"}},
		}},
	}); err != nil {
		t.Fatalf("conv1 ask_user: %v", err)
	}

	if got := f.noticesTo("conv1"); len(got) != 0 {
		t.Fatalf("expected 0 messages to main for non-decisions/non-leaders, got %d: %q", len(got), got)
	}
}

func TestLeaderDecisionRelayRankAndQueueWhenMainBusy(t *testing.T) {
	msg := relayMsg{Tool: leaderDecisionTool}
	if !msg.decisionWaiting() || msg.rank() != relayRankDecision {
		t.Fatalf("leader_decision priority: decisionWaiting=%v rank=%d, want true / %d", msg.decisionWaiting(), msg.rank(), relayRankDecision)
	}

	s, f, _, _, leadID := leaderDecisionSetup(t)
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Title: "Persona", Assistant: true, Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()},
		proto.Session{SessionID: leadID, MachineID: "server", Title: "AI 订阅与账号", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
	)
	waitFalse := false
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "主对话忙时排队验证？",
			"options":  []map[string]string{{"label": "同意"}, {"label": "拒绝"}},
		}},
	}); err != nil {
		t.Fatalf("ask_user while main busy: %v", err)
	}
	if len(f.noticesTo("conv1")) != 0 || s.queuedFor("conv1") != 1 {
		t.Fatalf("expected queued=1 sent=0 while main busy, got queued=%d sent=%d", s.queuedFor("conv1"), len(f.noticesTo("conv1")))
	}
	idle := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Title: "Persona", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
		{SessionID: leadID, MachineID: "server", Title: "AI 订阅与账号", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
	}
	f.setSessions("server", idle...)
	s.drainRelays("server", idle)
	waitFor(t, "queued leader decision delivered", func() bool { return len(f.noticesTo("conv1")) == 1 })
	if !strings.Contains(f.noticesTo("conv1")[0], "主对话忙时排队验证？") {
		t.Fatalf("delivered text mismatch: %q", f.noticesTo("conv1")[0])
	}
	_ = json.RawMessage(nil)
}
