//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func seedOverlapTodo(t *testing.T, s *Service, f *fakeHub, title, notes, tab, cwd, match string) Todo {
	t.Helper()
	todo := mustCreateTodo(t, t.Context(), s, title, notes)
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "previous", tab, cwd, "claude"); err != nil {
		t.Fatal(err)
	}
	todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "previous"}}
	f.mu.Lock()
	f.dispatchMatch = match
	f.mu.Unlock()
	return todo
}

func TestDispatchReuseHighOverlapRequiresAChoice(t *testing.T) {
	for _, entry := range []string{"task_plan", "agent_start", "Start"} {
		t.Run(entry, func(t *testing.T) {
			s, f, _ := briefService(t, "Can you reproduce it with a rotated phone?")
			intent := "Reproduce the landscape login crash on a rotated phone"
			planArgs := briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward"})
			planID, got, refused := "", "", false
			if entry == "Start" {
				got, refused = tool(t, s, "task_plan", planArgs)
				if planID = planIDRe.FindString(got); refused || planID == "" {
					t.Fatalf("waiting plan: %v %s", refused, got)
				}
			}
			todo := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/other-worktree", similarityReply)
			switch entry {
			case "task_plan":
				got, refused = tool(t, s, entry, planArgs)
			case "agent_start":
				got, refused = tool(t, s, entry, map[string]any{"machine": "box", "cwd": "/code/app", "prompt": intent, "worktree": map[string]string{"branch": "new-work"}})
			case "Start":
				if _, err := s.startPlan(t.Context(), planID, nil, false); err != nil {
					got, refused = err.Error(), true
				}
				if p, err := s.loadPlan(t.Context(), planID); err != nil || p.State != planOpen {
					t.Fatalf("plan did not stay open: %+v %v", p, err)
				}
			}
			if !refused || !strings.Contains(got, "high overlap") || !strings.Contains(got, todo.ID) || !strings.Contains(got, "agent_send") || !strings.Contains(got, "continues") || !strings.Contains(got, "distinct_from") {
				t.Fatalf("expected all three choices for %s: %v %s", todo.ID, refused, got)
			}
			f.mu.Lock()
			worktrees := len(f.worktrees)
			f.mu.Unlock()
			if todoCount(s) != 1 || len(f.started()) != 0 || worktrees != 0 {
				t.Fatalf("refusal mutated dispatch state: todos=%d starts=%d worktrees=%d", todoCount(s), len(f.started()), worktrees)
			}
		})
	}
}

func TestDispatchReuseOverlapDistinctReasonSurvivesStart(t *testing.T) {
	s, f, _ := briefService(t, "Independently verify on a clean checkout")
	todo := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/app", similarityReply)
	reason, intent := "Independent validation on a clean checkout", "Reproduce the landscape login crash on another device"
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward", "distinct_from": []TaskDistinctFrom{{TodoID: todo.ID, Reason: reason}}}))
	if id := planIDRe.FindString(got); refused || id == "" {
		t.Fatalf("separate work did not get a plan: %v %s", refused, got)
	} else if p, err := s.startPlan(t.Context(), id, nil, false); err != nil {
		t.Fatal(err)
	} else if b, ok := s.briefOfTodo(p.Tasks[0].TodoID); !ok || len(b.DistinctFrom) != 1 || b.DistinctFrom[0].Reason != reason {
		t.Fatalf("separation reason missing from new brief: %+v", b.DistinctFrom)
	}
}

func TestDispatchReuseChecksOverlapWhenRequestNamesMultipleTodos(t *testing.T) {
	s, f, _ := briefService(t, "")
	old := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/app", similarityReply)
	other := mustCreateTodo(t, t.Context(), s, "Update the billing receipts", "")
	f.setItems(proto.Item{ID: "request", Role: "user", Kind: proto.KindText, Text: "Compare " + other.ID + " with " + old.ID + ", then reproduce the landscape login crash."})
	intent := "Reproduce the landscape login crash on a rotated phone"
	if got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": intent, "prompt": intent, "owner_step": "outward"})); !refused || !strings.Contains(got, old.ID) || !strings.Contains(got, "high overlap") {
		t.Fatalf("multiple references bypassed the reuse choice for %s: %v %s", old.ID, refused, got)
	}
	if todoCount(s) != 2 || len(f.started()) != 0 {
		t.Fatal("refused planning started new work")
	}
}

func TestDispatchChecklistReferenceIsNotScopeEvidence(t *testing.T) {
	s, f, _ := briefService(t, "Repair fallback card delivery")
	old := seedOverlapTodo(t, s, f, "Deploy the approved release batch", "Deployment checklist: include #19596 before switching the service", "deploy", "/code/deploy", `{"candidate":1,"proposed_evidence":"#19596","existing_evidence":"#19596"}`)
	f.setSessions("box", proto.Session{SessionID: "previous", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
	for _, distinct := range [][]TaskDistinctFrom{nil, {{TodoID: old.ID, Reason: "Different functional scope: card delivery repair versus deploying a release checklist"}}} {
		if err := s.checkDispatchReuse(t.Context(), "conv1", PlanTask{Title: "Repair fallback card delivery", Prompt: "Investigate missing fallback cards, related to #19596", DistinctFrom: distinct}, nil); err != nil {
			t.Fatalf("distinct=%v: checklist falsely blocked repair: %v", len(distinct) > 0, err)
		}
	}
}

func TestSimilarDispatchUsesLauncherBudgetAndLogsFailureReason(t *testing.T) {
	ctx, directReq := t.Context(), ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		directReq = string(b)
		fmt.Fprintf(w, `{"model":"relay-model","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, similarityReply)
	}))
	defer srv.Close()
	f := newFakeHub().withMachine()
	f.ownModels, f.hello.Models.AI = true, ai.Config{BaseURL: srv.URL, APIKey: "test-key", Model: "relay-model", ReasoningEffort: "high"}
	s := newServiceOn(t, f, &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}})
	logs, devs := new(logBuffer), &viaDevs{Devices: &fakeDevices{}, run: true, text: similarityReply}
	s.logf = logs.logf
	existing := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "", "login", "/code/other-worktree", "")
	task := func(n int) PlanTask { return PlanTask{Title: "Fix landscape login crash", Prompt: fmt.Sprint(n)} }
	if got, matched := s.similarDispatch(ctx, task(0), nil, []Todo{existing}, true); !matched || got.ID != existing.ID || dispatchSimilarityBudget(true, "") != dispatchSimilarityTimeout || !strings.Contains(directReq, `"effort":"high"`) || strings.Contains(directReq, `"disabled"`) {
		t.Fatalf("direct API matched=%v id=%q budget=%s req=%q", matched, got.ID, dispatchSimilarityBudget(true, ""), directReq)
	}
	s.devs = devs
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti", Agent: "agy", API: "responses"}})
	if r := modelRequest(s, "PATCH", "inbox.triage", fmt.Sprintf(`{"revision":%d,"provider":"launcher.anti","model":%q}`, purposeOf(t, s, "inbox.triage").Revision, fmt.Sprintf("gemini-4-sim-%d", time.Now().UnixNano()))); r.Code != 200 {
		t.Fatalf("pick agy: %d %s", r.Code, r.Body.String())
	}
	if err := s.savePlan(ctx, &TaskPlan{ID: "plan-bg", Conversation: "conv1", State: planOpen, Tasks: []PlanTask{task(1), task(2)}}); err != nil {
		t.Fatal(err)
	} else if err := s.checkDispatchReuse(ctx, "conv1", task(0), nil); err == nil || !strings.Contains(err.Error(), existing.ID) {
		t.Fatalf("foreground check err=%v, want overlap with %s", err, existing.ID)
	} else if _, err := s.startPlan(ctx, "plan-bg", nil, false); err == nil || !strings.Contains(err.Error(), existing.ID) {
		t.Fatalf("foreground Start err=%v, want overlap with %s", err, existing.ID)
	} else if err := s.savePlan(ctx, &TaskPlan{ID: "plan-bg", Conversation: "conv1", State: planOpen, Tasks: []PlanTask{task(3), task(4)}}); err != nil {
		t.Fatal(err)
	}
	bgCtx, cancelBG := context.WithCancel(ctx)
	devs.onRun = cancelBG
	s.refreshOpenPlanSuspectedOverlaps(bgCtx, "conv1", s.currentTodoOverlapVersion())
	if cached := s.cachedPlanOverlaps("plan-bg"); len(cached) != 1 || cached[0].TaskIndex != 0 || string(cached[0].TodoID) != existing.ID {
		t.Fatalf("background refresh partial cache after timeout = %+v, want task 0 -> %s", cached, existing.ID)
	}
	s.clearPlanOverlapCache("plan-bg")
	devs.onRun = func() { s.bumpTodoOverlapVersion() }
	s.refreshOpenPlanSuspectedOverlaps(ctx, "conv1", s.currentTodoOverlapVersion())
	if len(s.tasks.overlapCache) != 0 {
		t.Fatal("background refresh wrote stale cache after todo version changed")
	}
	devs.viaMu.Lock()
	runs := append([]proto.ModelRunParams(nil), devs.runs...)
	devs.err = &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "model.run: no answer in 50s"}
	devs.viaMu.Unlock()
	if len(runs) != 5 || planOverlapRefreshTimeout < 2*dispatchSimilarityLauncherTimeout {
		t.Fatalf("runs=%d (%+v) refreshTimeout=%s", len(runs), runs, planOverlapRefreshTimeout)
	}
	for i, r := range runs {
		if r.Effort != "low" || !r.EffortOptional || (i < 3 && (r.TimeoutMS <= 0 || r.TimeoutMS > 18_000)) || (i >= 3 && (r.TimeoutMS <= 18_000 || r.TimeoutMS > 50_000)) {
			t.Fatalf("run[%d]=%+v, want fg(0..2)<=18s bg(3..4) in (18s,50s] low/optional", i, r)
		}
	}
	if _, matched := s.similarDispatch(ctx, task(5), nil, []Todo{existing}, true); matched || !strings.Contains(logs.String(), context.DeadlineExceeded.Error()) {
		t.Fatalf("timeout matched=%v logs=%q", matched, logs.String())
	}
	logs.b.Reset()
	putLaunchers(t, s)
	if _, matched := s.similarDispatch(ctx, task(6), nil, []Todo{existing}, false); matched || !strings.Contains(logs.String(), "dispatch reuse: similarity check unavailable:") || len(devs.runs) != 6 {
		t.Fatalf("resolve failure matched=%v runs=%d logs=%q", matched, len(devs.runs), logs.String())
	}
}

func TestDispatchReuseAllowsFiveIndependentTasksWithIncidentalContextMention(t *testing.T) {
	s, f, _ := briefService(t, "Please run 5 independent maintenance tasks; none of them should modify the landscape login crash fix.")
	// Even if a noisy judge would aggressively pick candidate 1 when asked, pre-filtering must keep unrelated tasks out.
	existing := seedOverlapTodo(t, s, f, "Fix the landscape crash on login", "Affects mobile orientation", "login", "/code/app",
		`{"candidate":1,"proposed_evidence":"landscape login crash","existing_evidence":"landscape crash on login"}`)
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "previous", Cwd: "/code/app", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})

	batch := []map[string]any{
		{"title": "Write log archive cleanup script", "goal": "Prune expired log archives via scripts/prune_logs.sh", "prompt": "Create scripts/prune_logs.sh. Keep separate from the landscape login crash task.", "cwd": "/code/ops", "machine": "box", "role": "worker", "readonly": true, "why": "box has scripts", "done_when": []string{"Script verified"}},
		{"title": "Add CSV invoice exporter", "goal": "Export monthly invoices in billing/export_csv.go", "prompt": "Implement billing/export_csv.go for monthly accounting.", "cwd": "/code/billing", "machine": "box", "role": "worker", "readonly": true, "why": "box has billing", "done_when": []string{"Exporter tested"}},
		{"title": "Refactor SQLite backup rotation", "goal": "Rotate nightly snapshots in storage/backup.go", "prompt": "Update storage/backup.go retention window.", "cwd": "/code/storage", "machine": "box", "role": "worker", "readonly": true, "why": "box has storage", "done_when": []string{"Rotation tested"}},
		{"title": "Fix webhook signature verification", "goal": "Validate HMAC headers in gateway/webhook.go", "prompt": "Check constant-time comparison in gateway/webhook.go.", "cwd": "/code/gateway", "machine": "box", "role": "worker", "readonly": true, "why": "box has gateway", "done_when": []string{"Signature test passes"}},
		{"title": "Update markdown table parser", "goal": "Handle escaped pipes in docs/parser.ts", "prompt": "Fix escaped pipe parsing in docs/parser.ts.", "cwd": "/code/docs", "machine": "box", "role": "worker", "readonly": true, "why": "box has docs", "done_when": []string{"Parser tests pass"}},
	}
	got, refused := tool(t, s, "task_plan", map[string]any{"tasks": batch})
	if refused {
		t.Fatalf("5 independent tasks were falsely blocked by %s: %s", existing.ID, got)
	}
}

func TestDispatchReuseCrossRepoAndClosedGuards(t *testing.T) {
	ctx := t.Context()
	s, f, _ := briefService(t, "Update billing webhook retry")
	existing := seedOverlapTodo(t, s, f, "Update billing webhook retry", "", "billing", "/repos/repo-a",
		`{"candidate":1,"proposed_evidence":"billing webhook retry","existing_evidence":"billing webhook retry"}`)
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "previous", Cwd: "/repos/repo-a", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
	now := s.taskMetaNow()
	s.tasks.dirMeta.worktree.mu.Lock()
	s.tasks.dirMeta.worktree.putAtLocked(now, now.Add(time.Hour), taskDirCacheKey("box", "/repos/repo-a"), proto.WorktreeStatus{Path: "/repos/repo-a"}, nil)
	s.tasks.dirMeta.worktree.putAtLocked(now, now.Add(time.Hour), taskDirCacheKey("box", "/repos/repo-b"), proto.WorktreeStatus{Path: "/repos/repo-b"}, nil)
	s.tasks.dirMeta.worktree.mu.Unlock()

	// Cross-repo task with distinct title (not exact normalized title match) must not be blocked by semantic overlap.
	crossRepo := PlanTask{Title: "Harden billing webhook retry backoff", Goal: "Add jitter in repo-b", Prompt: "Update billing webhook retry backoff.", Machine: "box", Cwd: "/repos/repo-b", Repo: "/repos/repo-b"}
	if err := s.checkDispatchReuse(ctx, "conv1", crossRepo, nil); err != nil {
		t.Fatalf("cross-repo task was falsely blocked: %v", err)
	}

	// Same-repo genuine duplicate must still be blocked.
	sameRepo := PlanTask{Title: "Harden billing webhook retry backoff", Goal: "Add jitter in repo-a", Prompt: "Update billing webhook retry backoff.", Machine: "box", Cwd: "/repos/repo-a", Repo: "/repos/repo-a"}
	if err := s.checkDispatchReuse(ctx, "conv1", sameRepo, nil); err == nil || !strings.Contains(err.Error(), existing.ID) {
		t.Fatalf("same-repo genuine duplicate was not blocked: %v", err)
	}

	// Stale closed todo (> dispatchRecentClose) must not trigger on an incidental 8-hex prefix or old todo ID.
	oldClosedAt := time.Now().Add(-2 * time.Hour)
	s.todos.mu.Lock()
	s.todos.todos[existing.ID].DoneAt = &oldClosedAt
	s.todos.todos[existing.ID].Agents[0].SessionID = "deadbeef-0000-7000-8000-000000000001"
	s.todos.mu.Unlock()
	if err := s.checkDispatchReuse(ctx, "conv1", PlanTask{Title: "Inspect commit deadbeef metrics", Prompt: "Check commit deadbeef.", Machine: "box", Cwd: "/repos/repo-b"}, &BriefRequest{Text: "Compare against commit deadbeef and " + existing.ID}); err != nil {
		t.Fatalf("stale closed todo falsely blocked new task: %v", err)
	}
}
