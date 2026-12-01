package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func housingBrowserDecision() map[string]any {
	return map[string]any{
		"verdict":   "needs_user",
		"why_owner": "priority",
		"reason":    "浏览器会话被占用，是否释放旧浏览器会话继续查询房补流程",
		"recommend": "释放旧浏览器会话",
		"options": []map[string]string{
			{"label": "释放旧浏览器会话", "leads_to": "关闭旧会话并继续获取字节房补申请流程"},
			{"label": "暂不释放，人工查看", "leads_to": "保留现有页面，等你手动处理"},
		},
		"cost_of_waiting": "房补流程查询暂时卡住",
	}
}

func cardReplySendsTo(f *fakeHub, conv string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, a := range f.sends {
		if a["session_id"] == conv {
			out = append(out, a)
		}
	}
	return out
}

func setupBackgroundSupervisor(t *testing.T, s *Service, f *fakeHub) string {
	t.Helper()
	bg := "bg_sup"
	enableResidentBackgroundForTest(s)
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = bg
		v.BackgroundSupervisorMachineID = "server"
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: bg, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	return bg
}

func TestCardReplyOptionEntersMainConversationWithLiveAgent(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	bg := setupBackgroundSupervisor(t, s, f)
	ctx := context.Background()
	title := "摸清字节房补申请流程"
	if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{Title: &title}); err != nil {
		t.Fatal(err)
	}
	waitsForReview(t, s, f, todo.ID, "浏览器会话被占用，请决定是否释放。")
	if _, err := reviewErr(s, todo.ID, housingBrowserDecision()); err != nil {
		t.Fatal(err)
	}

	beforeMain := len(cardReplySendsTo(f, "conv1"))
	beforeBg := len(cardReplySendsTo(f, bg))
	beforeAgent := len(sentToAgent(f))

	rec := answerAsk(s, todo.ID, map[string]string{"option": "释放旧浏览器会话"})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept failed: %d %s", rec.Code, rec.Body.String())
	}

	mainSends := cardReplySendsTo(f, "conv1")[beforeMain:]
	if len(mainSends) != 1 {
		t.Fatalf("expected 1 message in main conversation, got %d: %+v", len(mainSends), mainSends)
	}
	got := mainSends[0]
	text, _ := got["text"].(string)
	for _, want := range []string{"摸清字节房补申请流程", todo.ID, "释放旧浏览器会话"} {
		if !strings.Contains(text, want) {
			t.Errorf("main chat message missing %q:\n%s", want, text)
		}
	}
	if src, ok := got["message_source"].(*proto.MessageSource); ok && src != nil {
		t.Fatalf("card reply must enter as a normal user message, not message_source=%+v", src)
	}
	if hold, _ := got[holdPushesParam].(bool); hold {
		t.Fatalf("card reply must not hold pushes like a supervision turn")
	}
	if len(cardReplySendsTo(f, bg)) != beforeBg {
		t.Fatalf("live-agent option click should not send to background supervisor %s", bg)
	}
	if agentGot := sentToAgent(f)[beforeAgent:]; len(agentGot) != 1 || !strings.Contains(agentGot[0], "释放旧浏览器会话") {
		t.Fatalf("expected option forwarded to task agent, got %q", agentGot)
	}
}

func TestCardReplyOptionEntersMainConversationWhenAgentStopped(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	_ = setupBackgroundSupervisor(t, s, f)
	ctx := context.Background()
	title := "摸清字节房补申请流程"
	if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{Title: &title}); err != nil {
		t.Fatal(err)
	}
	waitsForReview(t, s, f, todo.ID, "浏览器会话被占用，请决定是否释放。")
	if _, err := reviewErr(s, todo.ID, housingBrowserDecision()); err != nil {
		t.Fatal(err)
	}

	// Simulate the task's agent having stopped before the user clicks the pending card option.
	stopped := idleAgent(time.Now().Add(-time.Hour))
	stopped.Status = proto.StatusInterrupted
	f.setSessions("box", stopped)

	beforeMain := len(cardReplySendsTo(f, "conv1"))
	rec := answerAsk(s, todo.ID, map[string]string{"option": "释放旧浏览器会话"})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["ok"] != true || resp["delivered"] != "none" {
		t.Fatalf("unexpected response body: %v", resp)
	}

	mainSends := cardReplySendsTo(f, "conv1")[beforeMain:]
	if len(mainSends) != 1 {
		t.Fatalf("stopped-agent card reply must still enter main conversation, got %d: %+v", len(mainSends), mainSends)
	}
	got := mainSends[0]
	text, _ := got["text"].(string)
	for _, want := range []string{"摸清字节房补申请流程", todo.ID, "释放旧浏览器会话"} {
		if !strings.Contains(text, want) {
			t.Errorf("main chat message missing %q:\n%s", want, text)
		}
	}
	if src, ok := got["message_source"].(*proto.MessageSource); ok && src != nil {
		t.Fatalf("card reply must not be folded as supervision: %+v", src)
	}
	if a := askOf(s, todo.ID); a == nil || a.AcceptedAt.IsZero() || listedAsk(t, s, todo.ID) != nil {
		t.Fatalf("ask not settled on %s: %+v", todo.ID, a)
	}
}

func TestCardReplyDoesNotCrossAttributeAcrossConcurrentTasks(t *testing.T) {
	s, f, housingTodo := newSupervisedService(t)
	bg := setupBackgroundSupervisor(t, s, f)
	ctx := context.Background()

	housingTitle := "摸清字节房补申请流程"
	if _, err := s.editTodo(ctx, housingTodo.ID, db.TodoEdit{Title: &housingTitle}); err != nil {
		t.Fatal(err)
	}

	// Create a second concurrent supervised task ("Herdr 看不到 Persona 启动") with its own agent s2.
	herdrTodo, err := s.createTodo(ctx, "Herdr 看不到 Persona 启动", "排查 Herdr 启动检测", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, herdrTodo.ID, "box", "s2", "Herdr 排查", "/code/herdr", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.updateSupervision(ctx, herdrTodo.ID, func(v *Supervision) bool {
		v.Supervisor = "conv1"
		v.DoneWhen = []string{"验证 Herdr 能看到 Persona 启动"}
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// Housing agent s1 stopped; Herdr agent s2 is live and gets sent back for rework round 1 by background supervisor.
	s1 := idleAgent(time.Now().Add(-time.Hour))
	s1.Status = proto.StatusInterrupted
	s2 := proto.Session{SessionID: "s2", MachineID: "box", Title: "Herdr 排查", Cwd: "/code/herdr", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: time.Now()}
	f.setSessions("box", s1, s2)

	// Background supervisor sends Herdr task into rework round 1, writing the rework SentLine into conv1's feed.
	rawRework, _ := json.Marshal(map[string]any{
		"todo_id": herdrTodo.ID,
		"verdict": "rework",
		"note":    "请补充实测证据",
		"checks":  []map[string]any{{"criterion": "验证 Herdr 能看到 Persona 启动", "met": false, "evidence": "尚未实测"}},
	})
	if _, err := s.runTool(ctx, "server", bg, "task_review", rawRework); err != nil {
		t.Fatalf("herdr rework review failed: %v", err)
	}

	// Put housing task into needs_user decision waiting for the owner.
	if _, _, err := s.updateSupervision(ctx, housingTodo.ID, func(v *Supervision) bool {
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, housingTodo.ID, housingBrowserDecision()); err != nil {
		t.Fatal(err)
	}

	// Snapshot sends right before clicking "释放旧浏览器会话" on the housing task's pending card.
	beforeMain := len(cardReplySendsTo(f, "conv1"))
	beforeAgentCalls := len(f.agentSent)

	rec := answerAsk(s, housingTodo.ID, map[string]string{"option": "释放旧浏览器会话"})
	if rec.Code != http.StatusOK {
		t.Fatalf("housing accept failed: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Main conversation receives a message attributed strictly to housingTodo, never to herdrTodo.
	mainSends := cardReplySendsTo(f, "conv1")[beforeMain:]
	if len(mainSends) != 1 {
		t.Fatalf("expected 1 main chat message for housing decision, got %d: %+v", len(mainSends), mainSends)
	}
	text, _ := mainSends[0]["text"].(string)
	for _, want := range []string{"摸清字节房补申请流程", housingTodo.ID, "释放旧浏览器会话"} {
		if !strings.Contains(text, want) {
			t.Errorf("main chat message missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"Herdr 看不到 Persona 启动", herdrTodo.ID, "验收没通过"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("main chat message cross-attributed to other task (%q):\n%s", forbidden, text)
		}
	}

	// 2. Housing ask is settled while Herdr task remains completely untouched in rework round 1.
	if listedAsk(t, s, housingTodo.ID) != nil || todoNow(s, housingTodo.ID).Supervision.State == reviewNeedsUser {
		t.Fatalf("housing task ask not settled")
	}
	if v := todoNow(s, herdrTodo.ID).Supervision; v == nil || v.State != reviewRework || v.Round != 1 {
		t.Fatalf("herdr supervision state changed unexpectedly: %+v", v)
	}

	// 3. Herdr's agent s2 must NOT receive the housing option.
	for _, sent := range f.agentSent[beforeAgentCalls:] {
		if sent["session_id"] == "s2" {
			t.Fatalf("herdr agent s2 received housing card reply: %+v", sent)
		}
	}
}

func TestCardReplyConclusionAndResponseEnterMainWithBackgroundSupervisor(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	_ = setupBackgroundSupervisor(t, s, f)
	ctx := context.Background()

	// 1. Fixed response ("explain_first") with background supervisor ON must also enter main conversation.
	waitsForReview(t, s, f, todo.ID, "两种走法：A 先灰度，B 直接全量。")
	if _, err := reviewErr(s, todo.ID, rolloutDecision()); err != nil {
		t.Fatal(err)
	}
	beforeMain := len(cardReplySendsTo(f, "conv1"))
	if rec := answerAsk(s, todo.ID, map[string]string{"response": respondExplainFirst}); rec.Code != http.StatusOK {
		t.Fatalf("explain_first failed: %d %s", rec.Code, rec.Body.String())
	}
	mainSends := cardReplySendsTo(f, "conv1")[beforeMain:]
	if len(mainSends) != 1 {
		t.Fatalf("expected fixed response to enter main conversation when background supervisor is active, got %d", len(mainSends))
	}
	text, _ := mainSends[0]["text"].(string)
	if !strings.Contains(text, todo.ID) || !strings.Contains(text, "先讲清背景") {
		t.Fatalf("unexpected fixed response text: %s", text)
	}

	// 2. Conclusion card ("Got it") enters main conversation bound to its todo ID.
	s2, f2, todo2 := newSupervisedService(t)
	_ = setupBackgroundSupervisor(t, s2, f2)
	waitsForReview(t, s2, f2, todo2.ID, "结论：已完成排查。")
	s2.askConclusion(ctx, todoNow(s2, todo2.ID), conclusionInput{Outcome: outcomeDone, Reason: "已完成排查"})
	beforeMain2 := len(cardReplySendsTo(f2, "conv1"))
	if rec := answerAsk(s2, todo2.ID, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("conclusion accept failed: %d %s", rec.Code, rec.Body.String())
	}
	mainSends2 := cardReplySendsTo(f2, "conv1")[beforeMain2:]
	if len(mainSends2) != 1 {
		t.Fatalf("expected conclusion ack to enter main conversation, got %d", len(mainSends2))
	}
	text2, _ := mainSends2[0]["text"].(string)
	if !strings.Contains(text2, todo2.ID) || !strings.Contains(text2, todo2.Title) {
		t.Fatalf("unexpected conclusion ack text: %s", text2)
	}
}

func TestCardReplyFreeTextAndTargetNeverRouteToBackgroundSupervisor(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	bg := setupBackgroundSupervisor(t, s, f)
	ctx := context.Background()
	title := "摸清字节房补申请流程"
	if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{Title: &title}); err != nil {
		t.Fatal(err)
	}
	cur := todoNow(s, todo.ID)

	// Even if a caller passes the background supervisor as preferredConv, cardReplyTarget must route to Main.
	if target, ok := s.cardReplyTarget(ctx, cur, bg); !ok || target != "conv1" {
		t.Fatalf("cardReplyTarget(bg) = %q, %v; want conv1, true", target, ok)
	}
	beforeMain := len(cardReplySendsTo(f, "conv1"))
	beforeBg := len(cardReplySendsTo(f, bg))
	if !s.relayCardReply(ctx, cur, acceptAsk{Conclusion: true, Outcome: outcomeDecide}, "", "", "先释放旧浏览器会话再重跑", nil, bg) {
		t.Fatal("relayCardReply returned false")
	}
	if len(cardReplySendsTo(f, bg)) != beforeBg {
		t.Fatal("card reply must never target background supervisor")
	}
	mainSends := cardReplySendsTo(f, "conv1")[beforeMain:]
	if len(mainSends) != 1 {
		t.Fatalf("expected 1 message in main conversation, got %d", len(mainSends))
	}
	text, _ := mainSends[0]["text"].(string)
	for _, want := range []string{"摸清字节房补申请流程", cur.ID, "先释放旧浏览器会话再重跑"} {
		if !strings.Contains(text, want) {
			t.Errorf("free-text card reply missing %q:\n%s", want, text)
		}
	}
}

func TestCardReplyQueuesWithOwnerPriorityWhenMainWorking(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	_ = setupBackgroundSupervisor(t, s, f)
	ctx := context.Background()
	title := "摸清字节房补申请流程"
	if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{Title: &title}); err != nil {
		t.Fatal(err)
	}
	waitsForReview(t, s, f, todo.ID, "浏览器会话被占用，请决定是否释放。")
	if _, err := reviewErr(s, todo.ID, housingBrowserDecision()); err != nil {
		t.Fatal(err)
	}

	// Main conversation is currently working and the owner just spoke (presence window active).
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})

	beforeMain := len(cardReplySendsTo(f, "conv1"))
	if rec := answerAsk(s, todo.ID, map[string]string{"option": "释放旧浏览器会话"}); rec.Code != http.StatusOK {
		t.Fatalf("accept failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(cardReplySendsTo(f, "conv1")) != beforeMain {
		t.Fatal("expected message to queue while main conversation is working")
	}
	queued, ok := s.queuedRelays()
	if !ok || len(queued["conv1"]) != 1 || !strings.Contains(queued["conv1"][0], "摸清字节房补申请流程") {
		t.Fatalf("unexpected queued relays: %v (ok=%v)", queued, ok)
	}

	// Once main conversation finishes its turn, Owner=true ensures immediate drain without waiting for ownerPresentFor.
	idle := []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
	f.setSessions("server", idle...)
	s.drainRelays("server", idle)
	waitFor(t, "queued card reply delivered to main", func() bool {
		return len(cardReplySendsTo(f, "conv1")) > beforeMain
	})
	text, _ := cardReplySendsTo(f, "conv1")[beforeMain]["text"].(string)
	if !strings.Contains(text, todo.ID) || !strings.Contains(text, "释放旧浏览器会话") {
		t.Fatalf("drained card reply wrong: %s", text)
	}
}
