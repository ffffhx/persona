package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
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

// deliverMainOwnerMessage simulates a confirmed, non-replayed owner message delivered into main chat ("conv1").
func deliverMainOwnerMessage(s *Service) {
	ctx := context.Background()
	time.Sleep(2 * time.Millisecond)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.ConversationSent(ctx, ConversationSent{MachineID: "server", SessionID: "conv1", Outcome: assistantwire.ConversationDelivered})
}

func TestLeaderAskUserWaitFalseRelaysToMainAndRequiresDeliveredOwnerMessageAndPreservesProvenance(t *testing.T) {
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

	// Scenario 2 / P0-2 gate:
	// (a) Before any owner message -> REFUSED.
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "before the owner replies") {
		t.Fatalf("expected refusal before owner spoke in main, got: %v", err)
	}

	// (b) Pre-delivery UserSpoke followed by ConversationFailed MUST NOT count as delivered owner reply!
	time.Sleep(2 * time.Millisecond)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.ConversationSent(ctx, ConversationSent{MachineID: "server", SessionID: "conv1", Outcome: assistantwire.ConversationFailed, Code: "node_offline", Error: "offline"})
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "before the owner replies") {
		t.Fatalf("Scenario 2 regression: failed send satisfied ownerSpokeAfter gate: %v", err)
	}

	// (c) Unknown delivery or bare replay UserSpoke (no ConversationDelivered) MUST NOT count either!
	time.Sleep(2 * time.Millisecond)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.ConversationSent(ctx, ConversationSent{MachineID: "server", SessionID: "conv1", Outcome: assistantwire.ConversationUnknown})
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "before the owner replies") {
		t.Fatalf("Scenario 2 regression: unknown delivery satisfied ownerSpokeAfter gate: %v", err)
	}

	// (d) Confirmed delivery unlocks main chat, while side conversation stays refused.
	deliverMainOwnerMessage(s)
	if _, err := runJSON(t, s, "side-conv-01", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": "不改"},
	}); err == nil || !strings.Contains(err.Error(), "assistant conversation") {
		t.Fatalf("side conversation answered leader's ask_user: %v", err)
	}

	// Free-text > 500 runes must be refused.
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"我的手机号要不要改名？": strings.Repeat("改", 501)},
	}); err == nil || !strings.Contains(err.Error(), "exceeds 500") {
		t.Fatalf("expected >500 rune answer refusal, got: %v", err)
	}

	// Main conversation answers after confirmed owner delivery (multi-line free text sanitized to single line).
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

	// Scenario 4 / P0-2 provenance check on BOTH body AND folded summary!
	rawAns, _ := json.Marshal(proto.Resolution{
		Answers:    q.answered[ix.ID],
		AnsweredBy: proto.AnsweredByAssistant,
		Reason:     "用户在主对话直接拍板",
	})
	if _, err := s.Action(ctx, Action{ActionID: "act_1", SessionID: leadID, Op: "answer", InteractionID: ix.ID, Answer: rawAns}); err != nil {
		t.Fatalf("Action ask_later: %v", err)
	}
	// P2-4: Second Action on already-answered ask_later card must return error (not silent OK).
	if _, err := s.Action(ctx, Action{ActionID: "act_2", SessionID: leadID, Op: "answer", InteractionID: ix.ID, Answer: rawAns}); err == nil {
		t.Fatal("P2-4 regression: duplicate Action on answered ask_later succeeded silently")
	}
	leadMsgs := f.noticesTo(leadID)
	if len(leadMsgs) == 0 {
		t.Fatal("leader did not receive ask_later relayed answer")
	}
	lastLead := leadMsgs[len(leadMsgs)-1]
	if strings.Contains(lastLead, "用户在卡片上回答了") {
		t.Fatalf("ask_later body spoofed direct card tap:\n%s", lastLead)
	}
	if !strings.Contains(lastLead, "主对话转达了用户的回复（经 interaction_answer 代答") {
		t.Fatalf("ask_later body missing relayed provenance:\n%s", lastLead)
	}
	folded := prompts.ParseInjected(lastLead)
	if folded == nil || folded.State != "ask_relayed" || folded.Line != "主对话代答了：先不改， 下周再看" {
		t.Fatalf("Scenario 4 regression: folded summary spoofed direct tap: %+v", folded)
	}
}

func TestLeaderAskUserTwoIndependentCardsBothRelay(t *testing.T) {
	// Scenario 3 / R1: Two distinct ask_user cards (different interaction_ids, no todo_id, same 是/否 options) MUST BOTH relay!
	s, f, _, _, leadID := leaderDecisionSetup(t)
	waitFalse := false
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "整理周报？",
			"options":  []map[string]string{{"label": "是"}, {"label": "否"}},
		}},
	}); err != nil {
		t.Fatalf("first ask_user: %v", err)
	}
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "整理周报也发给财务吗？",
			"options":  []map[string]string{{"label": "是"}, {"label": "否"}},
		}},
	}); err != nil {
		t.Fatalf("second ask_user: %v", err)
	}
	pending := s.pendingQuestions()
	if len(pending) != 2 || pending[0].ID == pending[1].ID {
		t.Fatalf("expected 2 distinct pending cards, got %+v", pending)
	}
	got := f.noticesTo("conv1")
	if len(got) != 2 {
		t.Fatalf("Scenario 3 (R1) regression: expected 2 relayed notifications for 2 distinct cards, got %d: %q", len(got), got)
	}
	if !strings.Contains(got[1], "财务") {
		t.Fatalf("second relayed notification missing '财务':\n%s", got[1])
	}
}

func TestLeaderAskUserLongOfferedOptionAcceptedAndMultiSelectFreeTextCapped(t *testing.T) {
	// P1-3 + P0-2 multi-select total length cap.
	s, _, q, _, leadID := leaderDecisionSetup(t)
	waitFalse := false
	longOpt := "保留现有全部配置并沿用历史路由规则（" + strings.Repeat("说明", 242) + "）" // 503 runes > 500
	if len([]rune(longOpt)) <= 500 {
		t.Fatalf("expected >500 rune offered option, got %d", len([]rune(longOpt)))
	}
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "选择保留策略？",
			"options":  []map[string]string{{"label": longOpt}, {"label": "重置"}},
		}},
	}); err != nil {
		t.Fatalf("ask_user long option: %v", err)
	}
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question":    "选择通知渠道？",
			"multiSelect": true,
			"options":     []map[string]string{{"label": "飞书"}, {"label": "邮件"}},
		}},
	}); err != nil {
		t.Fatalf("ask_user multi_select: %v", err)
	}
	var ixLong, ixMulti proto.Interaction
	for _, ix := range s.pendingQuestions() {
		q.pending[ix.ID] = ix
		if ix.Questions[0].Question == "选择保留策略？" {
			ixLong = ix
		} else {
			ixMulti = ix
		}
	}
	deliverMainOwnerMessage(s)

	// P1-3: Copying an offered 503-char option label verbatim MUST succeed.
	if out, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ixLong.ID,
		"answers": map[string]string{"选择保留策略？": longOpt},
	}); err != nil || !strings.Contains(out, longOpt) {
		t.Fatalf("P1-3 regression: 503-char offered option label rejected: %q %v", out, err)
	}

	// P0-2: Two 320-char free-text multi-select items (642 chars joined) MUST be refused.
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ixMulti.ID,
		"answers": map[string]any{"选择通知渠道？": []string{strings.Repeat("甲", 320), strings.Repeat("乙", 320)}},
	}); err == nil || !strings.Contains(err.Error(), "exceeds 500") {
		t.Fatalf("P0-2 multi-select regression: 642-char joined free-text was accepted: %v", err)
	}

	// Offered multi-select options succeed.
	if out, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ixMulti.ID,
		"answers": map[string]any{"选择通知渠道？": []string{"飞书", "邮件"}},
	}); err != nil || !strings.Contains(out, "飞书, 邮件") {
		t.Fatalf("multi-select offered options failed: %q %v", out, err)
	}
}

func TestLeaderAskUserIrreversibleRefusedByInteractionAnswer(t *testing.T) {
	s, f, q, _, leadID := leaderDecisionSetup(t)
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
	deliverMainOwnerMessage(s)

	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"确认永久删除线上旧数据库？": "确认删除"},
	}); err == nil || !strings.Contains(err.Error(), "irreversible") {
		t.Fatalf("expected irreversible refusal, got: %v", err)
	}
}

func TestLeaderAskUserWaitingRelaysToMainAndWakesUpWithProvenanceAndMultilineKey(t *testing.T) {
	s, f, _, _, leadID := leaderDecisionSetup(t)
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
	deliverMainOwnerMessage(s)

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

	// P1-3: 99-char option label must NOT be truncated so task_decided matches exact label.
	longOpt := "保持原样并保留通讯录中现有的所有历史联系人显示名称备注不作任何批量修改避免影响同步且保持各设备上的分组结构与头像缓存一致不做迁移覆盖处理以防联系记录错乱（九十九字完整方案名称校验用边界测试文本）"
	if len([]rune(longOpt)) < 95 {
		t.Fatalf("test option should be >=95 runes: %d", len([]rune(longOpt)))
	}

	res, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id":         todo.ID,
		"verdict":         reviewNeedsUser,
		"why_owner":       "priority",
		"reason":          "手机号显示名称采用哪个方案？",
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
	if !strings.Contains(res, "Do not ask them again with ask_user") {
		t.Fatalf("tool result should forbid duplicate ask_user: %q", res)
	}
	got := f.noticesTo("conv1")
	if len(got) != 1 || !strings.Contains(got[0], "选项「"+longOpt+"」（推荐）") {
		t.Fatalf("needs_user relay missing full untruncated option label:\n%q", got)
	}

	// P1-1: Even if leader ignores the hint and calls ask_user for the same still-pending task decision (non-是否/要不要),
	// alreadyRelayedNeedsUser suppresses a 2nd 🔔.
	waitFalse := false
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait":    waitFalse,
		"todo_id": todo.ID,
		"questions": []map[string]any{{
			"question": "手机号显示名称采用哪个方案？",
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
	t.Run("Scenario 1 / P0-1: real failure, fault, alert, degradation notices are NOT swallowed", func(t *testing.T) {
		s, f, _, _, leadID := leaderDecisionSetup(t)
		waitFalse := false
		// Short 3-token question ("整理周报？") — exact blind-review failure trigger!
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait": waitFalse,
			"questions": []map[string]any{{
				"question": "整理周报？",
				"options":  []map[string]string{{"label": "是"}, {"label": "否"}},
			}},
		}); err != nil {
			t.Fatalf("ask_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("expected 1 auto relay, got %d", len(f.noticesTo("conv1")))
		}

		// 1. Real product-rendered task failure notice containing the exact task name "整理周报".
		realFailNotice := prompts.RenderTaskNotice(prompts.TaskNotice{
			Title: "整理周报",
			State: "failed",
			Text:  "rpc: connection closed",
		})
		out1, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": realFailNotice,
		})
		if err != nil || strings.Contains(out1, "deduplicated") {
			t.Fatalf("Scenario 1 regression: real task failure notice swallowed: %q %v", out1, err)
		}

		// 2. Real ops incident notice with 故障/告警/降级 and matching topic words.
		out2, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」运维通知：整理周报依赖的数据网关发生故障，已触发核心告警并自动降级为只读模式，正在排查。",
		})
		if err != nil || strings.Contains(out2, "deduplicated") {
			t.Fatalf("Scenario 1 regression: ops fault/alert/degradation notice swallowed: %q %v", out2, err)
		}

		// 3. Account suspension urgent alert with same direction name.
		out3, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」：账号被封了，请立刻看下",
		})
		if err != nil || strings.Contains(out3, "deduplicated") {
			t.Fatalf("P0-1 regression: urgent alert swallowed: %q %v", out3, err)
		}

		if len(f.noticesTo("conv1")) != 4 {
			t.Fatalf("expected 4 messages in main (1 decision + 3 real notices), got %d", len(f.noticesTo("conv1")))
		}
	})

	t.Run("Scenario 1 / P1-2: same todoID disk/backup alert does NOT suppress or get suppressed in EITHER direction", func(t *testing.T) {
		// Direction A: decision first -> same-todo disk/backup alert sharing "灰度" and "10".
		s1, f1, _, todo1, lead1 := leaderDecisionSetup(t)
		agentTurn(s1, f1, proto.StatusWorking, "", 0)
		agentTurn(s1, f1, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending", func() bool { return todoNow(s1, todo1.ID).Supervision.State == reviewPending })
		if _, err := runJSON(t, s1, lead1, "task_review", map[string]any{
			"todo_id":         todo1.ID,
			"verdict":         reviewNeedsUser,
			"why_owner":       "priority",
			"reason":          "先灰度 10% 还是直接全量上线？",
			"recommend":       "先灰度 10%",
			"cost_of_waiting": "发布晚一天",
			"options": []map[string]string{
				{"label": "先灰度 10%", "leads_to": "观察一天"},
				{"label": "直接全量", "leads_to": "立刻生效"},
			},
		}); err != nil {
			t.Fatalf("needs_user: %v", err)
		}
		diskAlert := "任务 " + todo1.ID + " 告警：灰度集群只剩 10% 磁盘空间，备份失败。"
		outAlert, err := runJSON(t, s1, lead1, "conversation_send", map[string]any{"id": "conv1", "text": diskAlert})
		if err != nil || strings.Contains(outAlert, "deduplicated") {
			t.Fatalf("P1-2 direction A regression: disk alert swallowed: %q %v", outAlert, err)
		}
		if len(f1.noticesTo("conv1")) != 2 {
			t.Fatalf("P1-2 direction A: expected 2 messages, got %d", len(f1.noticesTo("conv1")))
		}
		// Genuine duplicate decision on the same todo IS still deduplicated!
		dupOut, err := runJSON(t, s1, lead1, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」待你拍板：任务 " + todo1.ID + " 先灰度 10% 还是直接全量上线？推荐先灰度 10%。",
		})
		if err != nil || !strings.Contains(dupOut, "deduplicated") {
			t.Fatalf("genuine duplicate should be deduplicated, got: %q %v", dupOut, err)
		}
		if len(f1.noticesTo("conv1")) != 2 {
			t.Fatalf("duplicate leaked to main: got %d", len(f1.noticesTo("conv1")))
		}

		// Direction B: disk/backup alert FIRST -> then needs_user decision on SAME todo MUST still relay!
		s2, f2, _, todo2, lead2 := leaderDecisionSetup(t)
		diskAlert2 := "任务 " + todo2.ID + " 告警：灰度集群只剩 10% 磁盘空间，备份失败。"
		if _, err := runJSON(t, s2, lead2, "conversation_send", map[string]any{"id": "conv1", "text": diskAlert2}); err != nil {
			t.Fatalf("disk alert first: %v", err)
		}
		agentTurn(s2, f2, proto.StatusWorking, "", 0)
		agentTurn(s2, f2, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending 2", func() bool { return todoNow(s2, todo2.ID).Supervision.State == reviewPending })
		if _, err := runJSON(t, s2, lead2, "task_review", map[string]any{
			"todo_id":         todo2.ID,
			"verdict":         reviewNeedsUser,
			"why_owner":       "priority",
			"reason":          "先灰度 10% 还是直接全量上线？",
			"recommend":       "先灰度 10%",
			"cost_of_waiting": "发布晚一天",
			"options": []map[string]string{
				{"label": "先灰度 10%", "leads_to": "观察一天"},
				{"label": "直接全量", "leads_to": "立刻生效"},
			},
		}); err != nil {
			t.Fatalf("needs_user after disk alert: %v", err)
		}
		if len(f2.noticesTo("conv1")) != 2 {
			t.Fatalf("P1-2 direction B regression: prior disk alert suppressed needs_user relay (got %d)", len(f2.noticesTo("conv1")))
		}
	})

	t.Run("P0-1: conversation_send first still suppresses identical same-todo choice ask_user", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		if _, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "「AI 订阅与账号」待你拍板：任务 " + todo.ID + " 发布策略选先灰度 10% 还是直接全量上线？选项：先灰度 10% / 直接全量上线",
		}); err != nil {
			t.Fatalf("conversation_send: %v", err)
		}
		waitFalse := false
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait":    waitFalse,
			"todo_id": todo.ID,
			"questions": []map[string]any{{
				"question": "发布策略选先灰度 10% 还是直接全量上线？",
				"options":  []map[string]string{{"label": "先灰度 10%"}, {"label": "直接全量上线"}},
			}},
		}); err != nil {
			t.Fatalf("ask_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("duplicate ask_user leaked after same-todo conversation_send: got %d", len(f.noticesTo("conv1")))
		}
	})

	t.Run("P2-2: failed conversation_send does NOT pollute dedup window", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		f.mu.Lock()
		f.failAssistant = errors.New("non-retryable model gone")
		f.mu.Unlock()
		if _, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 发布策略选先灰度 10% 还是直接全量上线？选项：先灰度 10% / 直接全量上线",
		}); err == nil {
			t.Fatal("expected failed conversation_send")
		}
		f.mu.Lock()
		f.failAssistant = nil
		f.mu.Unlock()
		waitFalse := false
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait":    waitFalse,
			"todo_id": todo.ID,
			"questions": []map[string]any{{
				"question": "发布策略选先灰度 10% 还是直接全量上线？",
				"options":  []map[string]string{{"label": "先灰度 10%"}, {"label": "直接全量上线"}},
			}},
		}); err != nil {
			t.Fatalf("ask_user: %v", err)
		}
		if len(f.noticesTo("conv1")) != 1 {
			t.Fatalf("P2-2 regression: failed conversation_send polluted dedup window, got %d relays", len(f.noticesTo("conv1")))
		}
	})
}

func TestLeaderDecisionNarrowDedupRules(t *testing.T) {
	t.Run("fault/alert notice with choice wording on SAME todo and pending ask is NEVER swallowed", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		agentTurn(s, f, proto.StatusWorking, "", 0)
		agentTurn(s, f, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
		if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
			"todo_id": todo.ID, "verdict": reviewNeedsUser, "why_owner": "priority",
			"reason": "先灰度 10% 还是直接全量上线？", "recommend": "先灰度 10%", "cost_of_waiting": "延后一天",
			"options": []map[string]string{{"label": "先灰度 10%", "leads_to": "观察"}, {"label": "直接全量上线", "leads_to": "生效"}},
		}); err != nil {
			t.Fatalf("needs_user: %v", err)
		}
		// Real incident notice sharing todo.ID, exact option labels, AND choice words ("还是", "？") MUST NOT be swallowed!
		alertOut, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 故障告警：先灰度 10% 节点已自动降级，直接全量上线还是立刻回滚？",
		})
		if err != nil || strings.Contains(alertOut, "deduplicated") {
			t.Fatalf("real fault/alert/degradation notice was swallowed: %q %v", alertOut, err)
		}
		if len(f.noticesTo("conv1")) != 2 {
			t.Fatalf("expected 2 messages (decision + fault alert), got %d", len(f.noticesTo("conv1")))
		}
	})

	t.Run("yes/no questions (是否 / 要不要) are NEVER deduplicated even on same todo and pending ask", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		agentTurn(s, f, proto.StatusWorking, "", 0)
		agentTurn(s, f, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
		if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
			"todo_id": todo.ID, "verdict": reviewNeedsUser, "why_owner": "priority",
			"reason": "手机号显示名称是否改名？", "recommend": "不改", "cost_of_waiting": "无",
			"options": []map[string]string{{"label": "改名", "leads_to": "改"}, {"label": "不改", "leads_to": "留"}},
		}); err != nil {
			t.Fatalf("needs_user: %v", err)
		}
		// Manual conversation_send with "是否" -> NOT deduplicated.
		out1, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 手机号显示名称是否改名？",
		})
		if err != nil || strings.Contains(out1, "deduplicated") {
			t.Fatalf("是否 question must NOT be deduplicated: %q %v", out1, err)
		}
		// Manual conversation_send with "要不要" -> NOT deduplicated.
		out2, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 手机号显示名称要不要改名？",
		})
		if err != nil || strings.Contains(out2, "deduplicated") {
			t.Fatalf("要不要 question must NOT be deduplicated: %q %v", out2, err)
		}
		// Follow-up ask_user with "是否" on same todo -> NOT deduplicated.
		waitFalse := false
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait":    waitFalse,
			"todo_id": todo.ID,
			"questions": []map[string]any{{
				"question": "手机号显示名称是否改名？",
				"options":  []map[string]string{{"label": "改名"}, {"label": "不改"}},
			}},
		}); err != nil {
			t.Fatalf("ask_user 是否: %v", err)
		}
		if len(f.noticesTo("conv1")) != 4 {
			t.Fatalf("expected all 4 messages (needs_user + 是否 send + 要不要 send + 是否 ask_user), got %d", len(f.noticesTo("conv1")))
		}
	})

	t.Run("no Dice-only dedup without same todo and active pending ask", func(t *testing.T) {
		s, f, _, todo, leadID := leaderDecisionSetup(t)
		waitFalse := false
		// 1. Without todo_id: identical text via conversation_send is NOT deduplicated (Dice-only path removed).
		if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
			"wait": waitFalse,
			"questions": []map[string]any{{
				"question": "发布策略选先灰度 10% 还是直接全量上线？",
				"options":  []map[string]string{{"label": "先灰度 10%"}, {"label": "直接全量上线"}},
			}},
		}); err != nil {
			t.Fatalf("ask_user no todo: %v", err)
		}
		outNoTodo, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "发布策略选先灰度 10% 还是直接全量上线？选项：先灰度 10% / 直接全量上线",
		})
		if err != nil || strings.Contains(outNoTodo, "deduplicated") {
			t.Fatalf("todo-less question must NOT be deduplicated by Dice alone: %q %v", outNoTodo, err)
		}

		// 2. Same todo_id, but pending ask ALREADY settled -> NOT deduplicated!
		agentTurn(s, f, proto.StatusWorking, "", 0)
		agentTurn(s, f, proto.StatusDone, "需要决定", 0)
		waitFor(t, "review pending", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
		if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
			"todo_id": todo.ID, "verdict": reviewNeedsUser, "why_owner": "priority",
			"reason": "发布策略选先灰度 10% 还是直接全量上线？", "recommend": "先灰度 10%", "cost_of_waiting": "延后",
			"options": []map[string]string{{"label": "先灰度 10%", "leads_to": "观察"}, {"label": "直接全量上线", "leads_to": "生效"}},
		}); err != nil {
			t.Fatalf("needs_user: %v", err)
		}
		if _, err := runJSON(t, s, "conv1", "task_decided", map[string]any{
			"todo_id": todo.ID, "option": "先灰度 10%", "said": "先灰度 10%",
		}); err != nil {
			t.Fatalf("settle needs_user: %v", err)
		}
		outAfterSettle, err := runJSON(t, s, leadID, "conversation_send", map[string]any{
			"id":   "conv1",
			"text": "任务 " + todo.ID + " 发布策略选先灰度 10% 还是直接全量上线？",
		})
		if err != nil || strings.Contains(outAfterSettle, "deduplicated") {
			t.Fatalf("already-settled ask must NOT trigger dedup: %q %v", outAfterSettle, err)
		}
	})
}

func TestUndeliveredKeptMessageUsesOwnTimestampNotNow(t *testing.T) {
	s, f, q, _, leadID := leaderDecisionSetup(t)
	ctx := context.Background()

	// Create a reversible leader ask_user card at T0.
	waitFalse := false
	if _, err := runJSON(t, s, leadID, "ask_user", map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "发布策略选先灰度 10% 还是直接全量上线？",
			"options":  []map[string]string{{"label": "先灰度 10%"}, {"label": "直接全量上线"}},
		}},
	}); err != nil {
		t.Fatalf("ask_user: %v", err)
	}
	pending := s.pendingQuestions()
	if len(pending) != 1 {
		t.Fatalf("pendingQuestions = %d, want 1", len(pending))
	}
	ix := pending[0]
	q.pending[ix.ID] = ix

	// Reverse case 1: An OLD kept undelivered message sent 10 minutes BEFORE the card lands NOW via undeliveredSend.
	// It MUST record k.At (not time.Now()), so it CANNOT masquerade as a post-card owner reply!
	oldSentAt := ix.CreatedAt.Add(-10 * time.Minute)
	s.undelivered.mu.Lock()
	s.undelivered.loaded = true
	s.undelivered.st = map[string][]keptMessage{
		"conv1": {{
			ID:      "msg-old-before-card",
			Machine: "server",
			Session: "conv1",
			Params:  map[string]any{"session_id": "conv1", "text": "旧消息", "client_msg_id": "msg-old-before-card"},
			Human:   true,
			At:      oldSentAt,
			State:   proto.UndeliveredWaiting,
		}},
	}
	s.undelivered.mu.Unlock()
	s.undeliveredSend(ctx, "conv1")

	if s.ownerSpokeAfter(ctx, "conv1", ix.CreatedAt) {
		t.Fatal("regression: old undelivered message landing after card creation satisfied ownerSpokeAfter using time.Now()")
	}
	if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"发布策略选先灰度 10% 还是直接全量上线？": "先灰度 10%"},
	}); err == nil || !strings.Contains(err.Error(), "before the owner replies") {
		t.Fatalf("old undelivered message wrongly unlocked interaction_answer: %v", err)
	}

	// Reverse case 2: A zero-timestamp kept message MUST NOT fabricate time.Now() either.
	s.undelivered.mu.Lock()
	s.undelivered.st["conv1"] = []keptMessage{{
		ID:      "msg-zero-ts",
		Machine: "server",
		Session: "conv1",
		Params:  map[string]any{"session_id": "conv1", "text": "无时间戳旧消息", "client_msg_id": "msg-zero-ts"},
		Human:   true,
		At:      time.Time{},
		State:   proto.UndeliveredWaiting,
	}}
	s.undelivered.mu.Unlock()
	s.undeliveredSend(ctx, "conv1")
	if s.ownerSpokeAfter(ctx, "conv1", ix.CreatedAt) {
		t.Fatal("regression: zero-timestamp undelivered message fabricated time.Now()")
	}

	// Positive case: A kept undelivered message genuinely sent AFTER ix.CreatedAt lands -> unlocks interaction_answer!
	afterSentAt := ix.CreatedAt.Add(5 * time.Millisecond)
	s.undelivered.mu.Lock()
	s.undelivered.st["conv1"] = []keptMessage{{
		ID:      "msg-new-after-card",
		Machine: "server",
		Session: "conv1",
		Params:  map[string]any{"session_id": "conv1", "text": "先灰度 10%", "client_msg_id": "msg-new-after-card"},
		Human:   true,
		At:      afterSentAt,
		State:   proto.UndeliveredWaiting,
	}}
	s.undelivered.mu.Unlock()
	s.undeliveredSend(ctx, "conv1")
	_ = f // keep fakeHub referenced
	if !s.ownerSpokeAfter(ctx, "conv1", ix.CreatedAt) {
		t.Fatal("kept message sent after card creation did not satisfy ownerSpokeAfter after delivery")
	}
	if out, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": leadID, "interaction_id": ix.ID,
		"answers": map[string]string{"发布策略选先灰度 10% 还是直接全量上线？": "先灰度 10%"},
	}); err != nil || !strings.Contains(out, "→ 先灰度 10%") {
		t.Fatalf("interaction_answer failed after post-card kept message delivered: %q %v", out, err)
	}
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

func TestLeaderDecisionQueueStaleDropAndRoundAwareCheck(t *testing.T) {
	msg := relayMsg{Tool: leaderDecisionTool}
	if !msg.decisionWaiting() || msg.rank() != relayRankDecision {
		t.Fatalf("leader_decision priority: decisionWaiting=%v rank=%d, want true / %d", msg.decisionWaiting(), msg.rank(), relayRankDecision)
	}

	s, f, _, todo, leadID := leaderDecisionSetup(t)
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
	if qr, ok := s.queuedRelays(); !ok || len(qr["conv1"]) != 1 || qr["conv1"][0] != "「AI 订阅与账号」· 待你决定" {
		t.Fatalf("queuedRelays = %v (ok=%v)", qr, ok)
	}

	// Resolve ask_user card before main becomes idle -> drainRelays drops stale queued message.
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

	// P2-3 round-aware stale check: Round A queued -> Round A settled -> Round B enters needs_user -> Round A msg MUST be stale!
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Title: "Persona", Assistant: true, Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()},
		proto.Session{SessionID: leadID, MachineID: "server", Title: "AI 订阅与账号", Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now().UTC()},
	)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "Round A", 0)
	waitFor(t, "review pending round A", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": reviewNeedsUser, "why_owner": "priority",
		"reason": "第一轮决策 A", "recommend": "选 A1", "cost_of_waiting": "延迟",
		"options": []map[string]string{{"label": "选 A1", "leads_to": "继续"}, {"label": "选 A2", "leads_to": "回退"}},
	}); err != nil {
		t.Fatalf("round A needs_user: %v", err)
	}
	s.relays.mu.Lock()
	roundAMsg := s.relays.st.Queue["conv1"][0]
	s.relays.mu.Unlock()
	if roundAMsg.State == "" {
		t.Fatal("P2-3: queued needs_user relayMsg missing round timestamp State")
	}

	// Settle Round A, then start Round B needs_user.
	if _, err := runJSON(t, s, "conv1", "task_decided", map[string]any{
		"todo_id": todo.ID, "option": "选 A1", "said": "选 A1",
	}); err != nil {
		t.Fatalf("settle round A: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "Round B", 0)
	waitFor(t, "review pending round B", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if _, err := runJSON(t, s, leadID, "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": reviewNeedsUser, "why_owner": "priority",
		"reason": "第二轮决策 B", "recommend": "选 B1", "cost_of_waiting": "延迟",
		"options": []map[string]string{{"label": "选 B1", "leads_to": "继续"}, {"label": "选 B2", "leads_to": "取消"}},
	}); err != nil {
		t.Fatalf("round B needs_user: %v", err)
	}
	s.relays.mu.Lock()
	qMsgs := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
	s.relays.mu.Unlock()
	if len(qMsgs) != 2 {
		t.Fatalf("expected 2 queued msgs (Round A + Round B), got %d", len(qMsgs))
	}
	if !s.leaderDecisionStale(context.Background(), roundAMsg) {
		t.Fatal("P2-3 regression: Round A queued message was NOT marked stale after Round B became active")
	}
	if s.leaderDecisionStale(context.Background(), qMsgs[1]) {
		t.Fatal("P2-3 regression: active Round B message was wrongly marked stale")
	}
}
