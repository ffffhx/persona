package assistant

import (
	"context"
	"encoding/json"
	"errors"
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

func TestLeaderAskUserWaitFalseRelaysToMainAndRequiresOwnerSpokeAndPreservesProvenance(t *testing.T) {
	s, f, q, _, leadID := leaderDecisionSetup(t)
	ctx := context.Background()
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
	if !strings.Contains(res, "ix_") || !strings.Contains(res, "main conversation has already been notified") {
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

	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	ix := pending[0]
	q.pending[ix.ID] = ix

	// P0-2 gate 1: Main MUST be refused BEFORE the owner actually speaks in main after ix.CreatedAt!
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "before the owner replies") {
		t.Fatalf("expected refusal before owner spoke in main, got: %v", err)
	}

	// Non-main side conversation must still be refused even after owner speaks.
	time.Sleep(2 * time.Millisecond)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	if _, err := runJSON(t, s, "side-conv-01", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "assistant conversation") {
		t.Fatalf("side conversation answered leader's ask_user: %v", err)
	}

	// P0-2 free-text > 500 runes must be refused.
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": strings.Repeat("改", 501)},
	}); err == nil || !strings.Contains(err.Error(), "exceeds 500") {
		t.Fatalf("expected >500 rune answer refusal, got: %v", err)
	}

	// Main conversation answers after owner spoke (multi-line free text sanitized to single line).
	ansOut, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "先不改，\n下周再看"},
		"reason":  "用户在主对话直接拍板",
	})
	if err != nil || !strings.Contains(ansOut, "我的手机号要不要改名？ → 先不改， 下周再看") {
		t.Fatalf("main interaction_answer failed: %q %v", ansOut, err)
	}
	if q.answered[ix.ID]["我的手机号要不要改名？"] != "先不改， 下周再看" {
		t.Fatalf("queue recorded answer = %v", q.answered[ix.ID])
	}

	// P0-2 provenance check on ask_later delivery: must NOT spoof "用户在卡片上回答了".
	rawAns, _ := json.Marshal(proto.Resolution{
		Answers:    q.answered[ix.ID],
		AnsweredBy: proto.AnsweredByAssistant,
		Reason:     "用户在主对话直接拍板",
	})
	if _, err := s.Action(ctx, Action{ActionID: "act_1", SessionID: leadID, Op: "answer", InteractionID: ix.ID, Answer: rawAns}); err != nil {
		t.Fatalf("Action ask_later: %v", err)
	}
	leadMsgs := f.noticesTo(leadID)
	if len(leadMsgs) == 0 {
		t.Fatal("leader did not receive ask_later relayed answer")
	}
	lastLead := leadMsgs[len(leadMsgs)-1]
	if strings.Contains(lastLead, "用户在卡片上回答了") {
		t.Fatalf("ask_later spoofed direct card tap:\n%s", lastLead)
	}
	if !strings.Contains(lastLead, "主对话转达了用户的回复（经 interaction_answer 代答") {
		t.Fatalf("ask_later missing relayed provenance:\n%s", lastLead)
	}
}

func TestLeaderAskUserIrreversibleRefusedByInteractionAnswer(t *testing.T) {
	s, f, q, _, leadID := leaderDecisionSetup(t)
	ctx := context.Background()
	waitFalse := false
	irrev := false
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait":       waitFalse,
		"reversible": irrev,
		"questions": []map[string]any{{
			"question": "确认永久删除线上旧数据库？",
			"options": []map[string]string{
				{"label": "确认删除", "description": "不可恢复"},
				{"label": "取消", "description": "保留现状"},
			},
		}},
	}); err != nil {
		t.Fatalf("irreversible ask_user: %v", err)
	}
	got := f.noticesTo("conv1")
	if len(got) != 1 || !strings.Contains(got[0], "不可逆高危确认") || strings.Contains(got[0], "调用 interaction_answer（") {
		t.Fatalf("irreversible relay text should forbid interaction_answer:\n%q", got)
	}
	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	ix := pending[0]
	q.pending[ix.ID] = ix
	time.Sleep(2 * time.Millisecond)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})

	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"确认永久删除线上旧数据库？": "确认删除"},
	}); err == nil || !strings.Contains(err.Error(), "irreversible") {
		t.Fatalf("expected irreversible refusal, got: %v", err)
	}
}

func TestLeaderAskUserWaitingRelaysToMainAndWakesUpWithProvenanceAndMultilineKey(t *testing.T) {
	s, f, _, _, leadID := leaderDecisionSetup(t)
	ctx := context.Background()
	longQ := "背景说明第一行：" + strings.Repeat("续费说明", 45) + "\n第二行：是否续费 Claude Max？"

	type askRes struct {
		out string
		err error
	}
	done := make(chan askRes, 1)
	go func() {
		out, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"questions": []map[string]any{{
				"question": longQ,
				"options": []map[string]string{
					{"label": "续费", "description": "下月继续扣款"},
					{"label": "取消", "description": "到期停止"},
				},
			}},
		})
		done <- askRes{out, err}
	}()

	waitFor(t, "main receives waiting ask_user relay", func() bool { return len(f.noticesTo("conv1")) == 1 })
	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	ix := pending[0]
	time.Sleep(2 * time.Millisecond)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})

	// P1-3: Answer using clipped oneLine key (200 chars) still maps cleanly back to original multi-line longQ!
	clippedKey := clip(oneLine(longQ), 200)
	out, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{clippedKey: "续费"},
		"reason":  "用户在主对话确认续费",
	})
	if err != nil || !strings.Contains(out, "→ 续费") {
		t.Fatalf("main interaction_answer with clipped multiline key failed: %q %v", out, err)
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("leader ask_user err: %v", r.err)
		}
		if strings.Contains(r.out, "The user answered:") {
			t.Fatalf("waiting ask_user spoofed direct user tap:\n%s", r.out)
		}
		if !strings.Contains(r.out, "Relayed from the main conversation via interaction_answer") || !strings.Contains(r.out, "→ 续费") {
			t.Fatalf("leader ask_user missing provenance or answer:\n%s", r.out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("leader waiting ask_user did not wake up after main answered")
	}
}

func TestLeaderNeedsUserRelaysFullOptionLabelAndBlocksFollowUpAskUserDup(t *testing.T) {
	s, f, _, todo, leadID := leaderDecisionSetup(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "需要你拍板方案", 0)
	waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })

	// P1-3: >80-char option label must NOT be truncated so task_decided matches exact label.
	longOpt := "保持原样并保留通讯录中现有的所有历史联系人显示名称备注不作任何批量修改避免影响同步（完整方案名称超过八十字符测试校验用）"
	if len([]rune(longOpt)) <= 40 {
		t.Fatalf("test option should be long: %d", len([]rune(longOpt)))
	}

	res, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id":         todo.ID,
		"verdict":         reviewNeedsUser,
		"why_owner":       "priority",
		"reason":          "手机号显示名称是否改名",
		"recommend":       longOpt,
		"cost_of_waiting": "延后整理通讯录",
		"options": []map[string]string{
			{"label": longOpt, "leads_to": "不改现有联系人名"},
			{"label": "改为备用号", "leads_to": "同步修改通讯录显示名"},
		},
	})
	if err != nil || !strings.Contains(res, "waits for the user") {
		t.Fatalf("task_review needs_user: %q %v", res, err)
	}
	// P1-1: tool result must NOT tell leader to call ask_user when already relayed to main!
	if !strings.Contains(res, "Do not ask them again with ask_user") {
		t.Fatalf("tool result should forbid duplicate ask_user: %q", res)
	}
	got := f.noticesTo("conv1")
	if len(got) != 1 || !strings.Contains(got[0], "选项「"+longOpt+"」（推荐）") {
		t.Fatalf("needs_user relay missing full untruncated option label:\n%q", got)
	}

	// P1-1: Even if leader ignores the hint and calls ask_user for the same decision, relayedMain suppresses a 2nd 🔔.
	waitFalse := false
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait":    waitFalse,
		"todo_id": todo.ID,
		"questions": []map[string]any{{
			"question": "手机号显示名称是否改名？",
			"options":  []map[string]string{{"label": longOpt}, {"label": "改为备用号"}},
		}},
	}); err != nil {
		t.Fatalf("follow-up ask_user: %v", err)
	}
	if len(f.noticesTo("conv1")) != 1 {
		t.Fatalf("P1-1 failed: follow-up ask_user sent duplicate 🔔 to main: got %d", len(f.noticesTo("conv1")))
	}

	// Main conversation completes decision directly with the exact untruncated option label via task_decided.
	decOut, err := runJSON(t, s, "conv1", "task_decided", map[string]any{
		"todo_id": todo.ID,
		"option":  longOpt,
		"said":    "保持原样就行，不用改",
	})
	if err != nil || !strings.Contains(decOut, "Recorded: the owner chose") {
		t.Fatalf("main task_decided failed: %q %v", decOut, err)
	}
	if st := todoNow(s, todo.ID).Supervision.State; st == reviewNeedsUser {
		t.Fatalf("task remained needs_user after main task_decided")
	}
}

func TestLeaderDecisionDedupPrecisionNoFalsePositives(t *testing.T) {
	t.Run("P0-1: unrelated urgent alert with same direction name is NOT swallowed", func(t *testing.T) {
		s, f, _, _, leadID := leaderDecisionSetup(t)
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
			t.Fatalf("expected 1 auto relay, got %d", len(f.noticesTo("conv1")))
		}

		// Exact blind-review counterexample: direction name + urgent alert about account suspension!
		out, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」：账号被封了，请立刻看下",
		})
		if err != nil {
			t.Fatalf("urgent alert conversation_send failed: %v", err)
		}
		if strings.Contains(out, "deduplicated") {
			t.Fatalf("P0-1 regression: unrelated urgent alert was falsely deduplicated: %q", out)
		}
		if len(f.noticesTo("conv1")) != 2 {
			t.Fatalf("P0-1 regression: urgent alert did not reach main, got %d messages", len(f.noticesTo("conv1")))
		}
	})

	t.Run("P1-2: same todoID progress or supplemental risk does NOT swallow real decision or alert", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		// 1. Leader first sends a progress message mentioning todo.ID.
		if _, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 进展：单测与构建均已完成，正在核对发布清单。",
		}); err != nil {
			t.Fatalf("progress conversation_send: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("expected 1 progress msg, got %d", len(f.noticesTo("conv1")))
		}

		// 2. Task enters needs_user on the SAME todo.ID -> real decision MUST still be relayed!
		agentTurn(s, f, proto.StatusWorking, "", 0)
		agentTurn(s, f, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
		if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
			"todo_id":         todo.ID,
			"verdict":         reviewNeedsUser,
			"why_owner":       "priority",
			"reason":          "先灰度 10% 还是直接全量上线",
			"recommend":       "先灰度 10%",
			"cost_of_waiting": "发布晚一天",
			"options": []map[string]string{
				{"label": "先灰度 10%", "leads_to": "观察一天"},
				{"label": "直接全量", "leads_to": "立刻生效"},
			},
		}); err != nil {
			t.Fatalf("needs_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 2 {
			t.Fatalf("P1-2 regression: progress msg with same todoID swallowed real needs_user relay (got %d)", len(f.noticesTo("conv1")))
		}

		// 3. Leader sends a supplemental risk warning with the SAME todo.ID -> MUST NOT be swallowed!
		suppOut, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 补充风险：生产密钥今晚过期，需要先轮换凭证。",
		})
		if err != nil || strings.Contains(suppOut, "deduplicated") {
			t.Fatalf("P1-2 regression: supplemental risk with same todoID was swallowed: %q %v", suppOut, err)
		}
		if len(f.noticesTo("conv1")) != 3 {
			t.Fatalf("expected 3 messages (progress + decision + risk), got %d", len(f.noticesTo("conv1")))
		}

		// 4. Genuine duplicate of the same decision on the same todo.ID IS deduplicated!
		dupOut, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」待你拍板：任务 " + todo.ID + " 先灰度 10% 还是直接全量上线？推荐先灰度 10%。",
		})
		if err != nil || !strings.Contains(dupOut, "deduplicated") {
			t.Fatalf("genuine duplicate should be deduplicated, got: %q %v", dupOut, err)
		}
		if len(f.noticesTo("conv1")) != 3 {
			t.Fatalf("duplicate leaked to main: got %d messages", len(f.noticesTo("conv1")))
		}
	})

	t.Run("P0-1: conversation_send first still suppresses identical ask_user", func(t *testing.T) {
		s, f, _, _, leadID := leaderDecisionSetup(t)
		if _, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」待你拍板：我的手机号要不要改名？选项：改名 / 不改",
		}); err != nil {
			t.Fatalf("conversation_send: %v", err)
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
			t.Fatalf("duplicate ask_user leaked after conversation_send: got %d", len(f.noticesTo("conv1")))
		}
	})

	t.Run("P2-2: failed conversation_send does NOT pollute dedup window", func(t *testing.T) {
		s, f, _, _, leadID := leaderDecisionSetup(t)
		f.mu.Lock()
		f.failAssistant = errors.New("non-retryable model gone")
		f.mu.Unlock()
		if _, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "我的手机号要不要改名？选项：改名 / 不改",
		}); err == nil {
			t.Fatal("expected failed conversation_send")
		}
		f.mu.Lock()
		f.failAssistant = nil
		f.mu.Unlock()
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
			t.Fatalf("P2-2 regression: failed conversation_send polluted dedup window, got %d relays", len(f.noticesTo("conv1")))
		}
	})
}

func TestLeaderDecisionNoSpamForProgressNonDecisionAndNonLeader(t *testing.T) {
	s, f, _, todo, leadID := leaderDecisionSetup(t)

	if _, err := runJSON(t, s, leadID, "leader_progress", map[string]any{
		"doing": "正在核对 4 个订阅账号的到期时间",
	}); err != nil {
		t.Fatalf("leader_progress: %v", err)
	}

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

func TestLeaderDecisionQueueStaleDropAndDrainWhenMainBusy(t *testing.T) {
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
	// P2-4: queuedRelays label has no redundant "的通知" suffix.
	if qr, ok := s.queuedRelays(); !ok || len(qr["conv1"]) != 1 || qr["conv1"][0] != "「AI 订阅与账号」· 待你决定" {
		t.Fatalf("queuedRelays = %v (ok=%v)", qr, ok)
	}

	// P2-3: Resolve the card before main becomes idle -> drainRelays drops the stale queued message without waking main!
	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	rawAns, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"主对话忙时排队验证？": "同意"}})
	if _, err := s.Action(context.Background(), Action{ActionID: "act_phone", SessionID: leadID, Op: "answer", InteractionID: pending[0].ID, Answer: rawAns}); err != nil {
		t.Fatalf("phone answer: %v", err)
	}
	idle := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Title: "Persona", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
		{SessionID: leadID, MachineID: "server", Title: "AI 订阅与账号", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
	}
	f.setSessions("server", idle...)
	s.drainRelays("server", idle)
	waitFor(t, "stale queued leader decision dropped", func() bool { return s.queuedFor("conv1") == 0 })
	if len(f.noticesTo("conv1")) != 0 {
		t.Fatalf("P2-3 regression: already-answered leader_decision woke main chat: %q", f.noticesTo("conv1"))
	}
}
