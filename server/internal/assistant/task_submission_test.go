package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func quietSubmissionTask(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, task := newSupervisedService(t)
	off := false
	setSettings(t, s, func(cfg *Settings) { cfg.MainSupervisesOwnTasks = &off })
	return s, f, task
}

func TestSubmissionCloseoutFromCurrentTurn(t *testing.T) {
	for _, tc := range []struct {
		name, sender, missing string
		closed                bool
	}{
		{"explicit delivery", "", "", true}, {"peer reply", "another-agent", "", false},
		{"contradictory closeout", "", "missing: last screenshot", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task := quietSubmissionTask(t)
			agentTurn(s, f, proto.StatusWorking, "", 0)
			at := time.Now()
			answer := "<closeout status=\"done\">\ndid: prepared the report\nartifact: doc https://example.org/report\n" + tc.missing + "\n</closeout>"
			f.mu.Lock()
			f.items = []proto.Item{{Kind: proto.KindText, Role: "user", Text: "prepare the report", From: tc.sender, TS: at},
				{Kind: proto.KindText, Role: "assistant", Text: answer, TS: at}}
			f.mu.Unlock()
			agentTurn(s, f, proto.StatusDone, answer, 0)
			cur := todoNow(s, task.ID)
			if (cur.DoneAt != nil) != tc.closed || f.judged != 0 {
				t.Fatalf("closed=%v, judgments=%d", cur.DoneAt, f.judged)
			}
			if tc.missing != "" && (cur.Supervision.State != reviewPending || cur.Supervision.Submission.Hold == "") {
				t.Fatal("conflicting evidence was not held")
			}
			if tc.sender != "" && cur.Supervision.Submission != nil {
				t.Fatal("peer delivered main task")
			}
		})
	}
}

func TestSubmissionIndependentReview(t *testing.T) {
	s, f, task := quietSubmissionTask(t)
	s.superviseTodo(context.Background(), task.ID, "conv1", []string{"报告必须经过独立验收"}, 0)
	task = todoNow(s, task.ID)
	a := task.Agents[0]
	_, err := s.reportNow(context.Background(), task, a.MachineID, a.SessionID, upReportDone, "报告已提交", []string{"https://example.org/report"}, 0, 0, time.Now())
	cur := todoNow(s, task.ID)
	if err != nil || cur.DoneAt != nil || cur.Supervision.State != reviewPending || f.judged != 0 || cur.Supervision.Submission == nil ||
		!cur.Supervision.Submission.Told || s.routineTaskUpdate(superviseSignal{Todo: task.ID, Kind: sigReview}) {
		t.Fatalf("review was lost: %v %+v", err, cur.Supervision)
	}
	if !strings.Contains(cur.Supervision.Submission.Notice, "待复核") {
		t.Fatal(cur.Supervision.Submission.Notice)
	}
	cur.Supervision.DoneWhen = []string{"无需独立验收"}
	if independentSubmissionReview(cur) {
		t.Fatal("disabled review was requested")
	}
}

func TestSubmissionUsesForgeAndRunningBuild(t *testing.T) {
	s, _, task := quietSubmissionTask(t)
	url := "https://github.com/example/app/pull/7"
	for _, tc := range []struct {
		name, checks         string
		success, live, claim bool
		want, conflict       string
	}{
		{"skipped checks", "success", false, false, false, "", ""},
		{"successful CI", "success", true, true, false, "CI 检查通过", ""},
		{"failed CI", "failure", false, false, false, "CI 检查失败", "CI 检查失败"},
		{"delivered an investigation of failing CI", "failure", false, false, false, "CI 检查失败", ""},
		{"contradictory deployment", "none", false, false, true, "", "未包含"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := "1234567890abcdef"
			s.deploy.hubBuild = func(context.Context) (string, string, error) { return "", hub, nil }
			s.deploy.cache = nil
			s.deploy.forge = &statusForge{fakeForge: fakeForge{merged: true, sha: "7654321", contains: map[string]bool{hub: tc.live}},
				status: TodoPRStatus{HeadOID: "7654321", Checks: tc.checks, SuccessfulCheck: tc.success}}
			facts, hold := s.submissionEvidence(context.Background(), task, submissionPart{Link: url, ClaimsLive: tc.claim, ClaimsCI: tc.name == "failed CI"})
			if !strings.Contains(facts, tc.want) || tc.want == "" && facts != "" || strings.Contains(facts, "已上线") != tc.live ||
				!strings.Contains(hold, tc.conflict) || tc.conflict == "" && hold != "" {
				t.Fatalf("facts %q, hold %q", facts, hold)
			}
		})
	}
}

func TestSubmissionRequiresEveryWorkerAndRecoversDelivery(t *testing.T) {
	ctx := context.Background()
	s, f, task := quietSubmissionTask(t)
	a := task.Agents[0]
	b := a
	b.SessionID = "another-worker"
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Agents = append(s.todos.todos[task.ID].Agents, b)
	s.todos.mu.Unlock()
	for i, agent := range []TodoAgent{a, b} {
		now := time.Now()
		if err := s.recordTaskSubmission(ctx, task, submissionPart{Machine: agent.MachineID, Session: agent.SessionID, At: now, Result: agent.SessionID}, now); err != nil {
			t.Fatal(err)
		}
		cur := todoNow(s, task.ID)
		if (cur.DoneAt != nil) != (i == 1) {
			t.Fatalf("closed after worker %d: %+v", i, cur)
		}
		restored := supervisionFromRow(cur.Supervision.row(task.ID))
		if sub := restored.Submission; sub == nil || len(sub.Parts) != i+1 || sub.Told != (i == 1) {
			t.Fatalf("lost submission across storage: %+v", sub)
		}
	}
	s.retryTaskSubmissions(ctx)
	if len(f.noticesTo("conv1")) != 1 {
		t.Fatal("delivery repeated")
	}
}

func TestSubmissionRecoversAfterDatabaseRestart(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, newDatabase(t), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	s, _, task := newSupervisedServiceOn(t, database)
	off := false
	setSettings(t, s, func(cfg *Settings) { cfg.MainSupervisesOwnTasks = &off })
	at := time.Now().UTC()
	// Simulate manager shutdown immediately after committing the outbox.
	_, _, err = s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
		v.Submission = &taskSubmission{Scope: submissionScope(task), At: at, Reason: "Agent 已交付：修复登录", Notice: "recovered worker submission", Main: "conv1"}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	again, f := newQuietServiceOn(t, database)
	again.retryTaskSubmissions(ctx)
	cur := todoNow(again, task.ID)
	if cur.DoneAt == nil || cur.Supervision.Submission == nil || !cur.Supervision.Submission.Told ||
		len(f.noticesTo("conv1")) != 1 || f.judged != 0 {
		t.Fatalf("handoff not recovered: %+v", cur.Supervision)
	}
	third, other := newQuietServiceOn(t, database)
	third.retryTaskSubmissions(ctx)
	if len(other.noticesTo("conv1")) != 0 {
		t.Fatal("restart duplicated the notification")
	}
}
