package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func runWaitingAskUser(t *testing.T, s *Service, session string, args any, answer map[string]string) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]bool{}
	for _, q := range s.pendingQuestions() {
		before[q.ID] = true
	}
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := s.toolAskUser(context.Background(), "server", session, raw)
		done <- result{text: text, err: err}
	}()
	var ix proto.Interaction
	waitFor(t, "ask_user card", func() bool {
		for _, q := range s.pendingQuestions() {
			if !before[q.ID] {
				ix = q
				return true
			}
		}
		return false
	})
	payload, err := json.Marshal(proto.Resolution{Answers: answer})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: ix.ID, Answer: payload}); err != nil {
		t.Fatalf("Action answer: %v", err)
	}
	res := <-done
	return res.text, res.err
}

func TestAskUserAnswerAutoRecordsMatchingTaskDecision(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "两种走法：先灰度 10% 或直接全量。")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}
	sent := len(sentToAgent(f))

	text, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"questions": []map[string]any{{
			"question": "先灰度还是直接全量？",
			"header":   "发布策略",
			"options": []map[string]any{
				{"label": "先灰度 10% (Recommended)"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"先灰度还是直接全量？": "直接全量"})
	if err != nil {
		t.Fatalf("toolAskUser: %v", err)
	}
	if !strings.Contains(text, "直接全量") || !strings.Contains(text, todo.ID) {
		t.Fatalf("unexpected ask_user output: %q", text)
	}
	if got := sentToAgent(f)[sent:]; len(got) != 0 {
		t.Fatalf("ask_user auto-record must not duplicate agent_send: %q", got)
	}
	a := askOf(s, todo.ID)
	if a == nil || a.AcceptedAt.IsZero() || a.ByDefault || a.Chosen != "直接全量" {
		t.Fatalf("task decision was not settled: %+v", a)
	}
	if listedAsk(t, s, todo.ID) != nil || todoNow(s, todo.ID).Supervision.State == reviewNeedsUser {
		t.Fatalf("task still waits in needs_user: ask=%+v state=%q", listedAsk(t, s, todo.ID), todoNow(s, todo.ID).Supervision.State)
	}
	pastDeadline(t, s, todo.ID)
	s.sweepDecisionDeadlines(time.Now())
	if got := sentToAgent(f)[sent:]; len(got) != 0 {
		t.Fatalf("deadline default fired after ask_user settled decision: %q", got)
	}
}

func TestAskUserRecommendedSuffixMatchesTaskDecision(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "两种走法")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}
	_, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"questions": []map[string]any{{
			"question": "先灰度还是直接全量",
			"options": []map[string]any{
				{"label": "先灰度 10% (Recommended)"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"先灰度还是直接全量": "先灰度 10% (Recommended)"})
	if err != nil {
		t.Fatalf("toolAskUser: %v", err)
	}
	a := askOf(s, todo.ID)
	if a == nil || a.AcceptedAt.IsZero() || a.Chosen != "" || listedAsk(t, s, todo.ID) != nil ||
		todoNow(s, todo.ID).Supervision.State == reviewNeedsUser {
		t.Fatalf("recommended option was not settled cleanly: %+v", a)
	}
}

func TestAskUserNoWaitAnswerAutoRecordsMatchingTaskDecision(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "两种走法")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}
	waitFalse := false
	raw, _ := json.Marshal(map[string]any{
		"wait": waitFalse,
		"questions": []map[string]any{{
			"question": "先灰度还是直接全量？",
			"options": []map[string]any{
				{"label": "先灰度 10%"},
				{"label": "直接全量"},
			},
		}},
	})
	if _, err := s.toolAskUser(context.Background(), "server", "conv1", raw); err != nil {
		t.Fatalf("toolAskUser wait=false: %v", err)
	}
	qs := s.pendingQuestions()
	if len(qs) != 1 {
		t.Fatalf("expected 1 pending ask_user, got %d", len(qs))
	}
	payload, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"先灰度还是直接全量？": "直接全量"}})
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: qs[0].ID, Answer: payload}); err != nil {
		t.Fatalf("Action answer: %v", err)
	}
	a := askOf(s, todo.ID)
	if a == nil || a.AcceptedAt.IsZero() || a.Chosen != "直接全量" || listedAsk(t, s, todo.ID) != nil ||
		todoNow(s, todo.ID).Supervision.State == reviewNeedsUser {
		t.Fatalf("wait=false ask_user did not settle task decision: %+v", a)
	}
}

func TestAskUserUnrelatedGenericOptionsDoNotSettleTask(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "是否把网关改动部署到生产环境")
	genericDecision := map[string]any{
		"verdict":         "needs_user",
		"why_owner":       "irreversible",
		"reason":          "是否把网关改动部署到生产环境",
		"recommend":       "确认",
		"cost_of_waiting": "改动暂不上线",
		"options": []map[string]any{
			{"label": "确认", "leads_to": "部署到生产"},
			{"label": "取消", "leads_to": "保持现状"},
		},
	}
	if _, err := reviewErr(s, todo.ID, genericDecision); err != nil {
		t.Fatal(err)
	}

	// Unrelated question with the exact same Confirm/Cancel options must NOT settle the task.
	if _, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"questions": []map[string]any{{
			"question": "确定要删除明天下午3点的周会日程吗？",
			"options": []map[string]any{
				{"label": "确认"},
				{"label": "取消"},
			},
		}},
	}, map[string]string{"确定要删除明天下午3点的周会日程吗？": "确认"}); err != nil {
		t.Fatalf("toolAskUser unrelated: %v", err)
	}
	if listedAsk(t, s, todo.ID) == nil || todoNow(s, todo.ID).Supervision.State != reviewNeedsUser {
		t.Fatal("unrelated ask_user falsely settled the task decision")
	}

	// Asking about the actual task with the same Confirm/Cancel options DOES settle it.
	if _, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"questions": []map[string]any{{
			"question": "是否把网关改动部署到生产环境？",
			"options": []map[string]any{
				{"label": "确认"},
				{"label": "取消"},
			},
		}},
	}, map[string]string{"是否把网关改动部署到生产环境？": "确认"}); err != nil {
		t.Fatalf("toolAskUser matching: %v", err)
	}
	if listedAsk(t, s, todo.ID) != nil || todoNow(s, todo.ID).Supervision.State == reviewNeedsUser {
		t.Fatal("matching ask_user with generic options failed to settle the task decision")
	}
}

func TestAskUserAmbiguousAndUnauthorizedDecisionsAreNotAutoRecorded(t *testing.T) {
	s, f, todo1 := newSupervisedService(t)
	waitsForReview(t, s, f, todo1.ID, "A 服务发布方式")
	dec1 := map[string]any{
		"verdict":         "needs_user",
		"why_owner":       "priority",
		"reason":          "支付网关 A 服务先灰度还是直接全量",
		"recommend":       "先灰度 10%",
		"cost_of_waiting": "A 服务上线延后",
		"options": []map[string]any{
			{"label": "先灰度 10%", "leads_to": "A 灰度"},
			{"label": "直接全量", "leads_to": "A 全量"},
		},
	}
	if _, err := reviewErr(s, todo1.ID, dec1); err != nil {
		t.Fatal(err)
	}
	todo2, err := s.newTodo(context.Background(), "订单服务 B 发布", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(context.Background(), todo2.ID, func(v *Supervision) bool {
		v.Supervisor = "conv1"
		v.ExpectMinutes = 30
		v.State = reviewPending
		v.UpdatedAt = time.Now().UTC()
		return true
	}); err != nil {
		t.Fatal(err)
	}
	dec2 := map[string]any{
		"verdict":         "needs_user",
		"why_owner":       "priority",
		"reason":          "订单服务 B 先灰度还是直接全量",
		"recommend":       "先灰度 10%",
		"cost_of_waiting": "B 服务上线延后",
		"options": []map[string]any{
			{"label": "先灰度 10%", "leads_to": "B 灰度"},
			{"label": "直接全量", "leads_to": "B 全量"},
		},
	}
	if _, err := reviewErr(s, todo2.ID, dec2); err != nil {
		t.Fatal(err)
	}

	// Unauthorized conversation cannot settle either task.
	if _, err := runWaitingAskUser(t, s, "conv-other", map[string]any{
		"questions": []map[string]any{{
			"question": "订单服务 B 先灰度还是直接全量？",
			"options": []map[string]any{
				{"label": "先灰度 10%"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"订单服务 B 先灰度还是直接全量？": "直接全量"}); err != nil {
		t.Fatalf("toolAskUser unauthorized: %v", err)
	}
	if listedAsk(t, s, todo2.ID) == nil {
		t.Fatal("unauthorized conversation settled task decision")
	}

	// Ambiguous question matching both tasks equally settles neither.
	if _, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"questions": []map[string]any{{
			"question": "选哪个？",
			"options": []map[string]any{
				{"label": "先灰度 10%"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"选哪个？": "直接全量"}); err != nil {
		t.Fatalf("toolAskUser ambiguous: %v", err)
	}
	if listedAsk(t, s, todo1.ID) == nil || listedAsk(t, s, todo2.ID) == nil {
		t.Fatal("ambiguous ask_user should not settle either task")
	}

	// Specific question naming B settles only todo2, leaving todo1 waiting.
	if _, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"questions": []map[string]any{{
			"question": "订单服务 B 先灰度还是直接全量？",
			"options": []map[string]any{
				{"label": "先灰度 10%"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"订单服务 B 先灰度还是直接全量？": "直接全量"}); err != nil {
		t.Fatalf("toolAskUser specific B: %v", err)
	}
	if listedAsk(t, s, todo2.ID) != nil || todoNow(s, todo2.ID).Supervision.State == reviewNeedsUser {
		t.Fatal("specific ask_user failed to settle todo2")
	}
	if listedAsk(t, s, todo1.ID) == nil || todoNow(s, todo1.ID).Supervision.State != reviewNeedsUser {
		t.Fatal("settling todo2 unexpectedly touched todo1")
	}
}

func TestAskUserExplicitTodoIDAndNonMatchingAnswer(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "两种走法")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}

	// Free-form answer not matching any option leaves the decision open.
	if _, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"todo_id": todo.ID,
		"questions": []map[string]any{{
			"question": "选哪个？",
			"options": []map[string]any{
				{"label": "先灰度 10%"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"选哪个？": "明天再看"}); err != nil {
		t.Fatalf("toolAskUser non-matching answer: %v", err)
	}
	if listedAsk(t, s, todo.ID) == nil || todoNow(s, todo.ID).Supervision.State != reviewNeedsUser {
		t.Fatal("non-matching free-form answer should not settle decision")
	}

	// Explicit todo_id with matching answer settles the decision even with a terse question.
	if _, err := runWaitingAskUser(t, s, "conv1", map[string]any{
		"todo_id": todo.ID,
		"questions": []map[string]any{{
			"question": "选哪个？",
			"options": []map[string]any{
				{"label": "先灰度 10%"},
				{"label": "直接全量"},
			},
		}},
	}, map[string]string{"选哪个？": "A. 直接全量"}); err != nil {
		t.Fatalf("toolAskUser explicit todo_id: %v", err)
	}
	a := askOf(s, todo.ID)
	if a == nil || a.AcceptedAt.IsZero() || a.Chosen != "直接全量" || listedAsk(t, s, todo.ID) != nil {
		t.Fatalf("explicit todo_id ask_user did not settle decision: %+v", a)
	}
}

func TestAskUserDismissedOrAssistantAnsweredDoesNotSettleTask(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	waitsForReview(t, s, f, todo.ID, "两种走法")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{
		ID:        "ix_test123",
		MachineID: "server",
		SessionID: "conv1",
		ToolName:  "ask_user",
		Questions: []proto.Question{{
			Question: "先灰度还是直接全量",
			Options: []proto.QuestionOption{
				{Label: "先灰度 10%"},
				{Label: "直接全量"},
			},
		}},
	}
	// Dismissed / cancelled / non-user answers must not record an owner decision.
	for _, res := range []proto.Resolution{
		{Dismiss: true, Answers: map[string]string{"先灰度还是直接全量": "直接全量"}},
		{Cancel: true, Answers: map[string]string{"先灰度还是直接全量": "直接全量"}},
		{AnsweredBy: proto.AnsweredByAssistant, Answers: map[string]string{"先灰度还是直接全量": "直接全量"}},
		{Remembered: true, Answers: map[string]string{"先灰度还是直接全量": "直接全量"}},
	} {
		if got := s.recordAskUserDecisions(context.Background(), "server", "conv1", ix, res); len(got) != 0 {
			t.Fatalf("non-owner resolution %+v unexpectedly settled %+v", res, got)
		}
	}
	if listedAsk(t, s, todo.ID) == nil || todoNow(s, todo.ID).Supervision.State != reviewNeedsUser {
		t.Fatal("non-owner resolutions changed pending decision")
	}
}

