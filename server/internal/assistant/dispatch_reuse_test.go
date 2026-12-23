//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func markReadonlyTodo(s *Service, id string) {
	s.reports.mu.Lock()
	s.reports.loaded = true
	s.reports.stages = map[string]todoStage{id: {Readonly: true}}
	s.reports.mu.Unlock()
}

func TestDispatchReuseStopsPlanAndDirectStart(t *testing.T) {
	calls := []struct {
		name string
		args any
	}{
		{"task_plan", briefTask(nil)},
		{"agent_start", map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "Investigate coverage",
			"worktree": map[string]string{"branch": "new-work"}}},
	}
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			s, f, _ := briefService(t, "")
			todo := mustCreateTodo(t, t.Context(), s, "Investigate coverage", "")
			session := "01a20000-0000-7000-8000-000000000001"
			if err := s.linkTodoAgent(t.Context(), todo.ID, "box", session, "coverage", "/code/app", "claude"); err != nil {
				t.Fatal(err)
			}
			for _, reference := range []string{todo.ID, session, session[:8]} {
				f.setItems(proto.Item{ID: "request", Role: "user", Kind: proto.KindText, Text: "Continue work on " + reference})
				got, refused := tool(t, s, call.name, call.args)
				if !refused || !strings.Contains(got, todo.ID) || !strings.Contains(got, "distinct_from") {
					t.Fatalf("expected reuse choice for %s: %v %s", reference, refused, got)
				}
				if n := todoCount(s); n != 1 || len(f.started()) != 0 {
					t.Fatalf("refusal changed state: todos=%d starts=%d", n, len(f.started()))
				}
			}
		})
	}
}

func TestDispatchReuseRechecksSavedPlanAtStart(t *testing.T) {
	s, f, _ := briefService(t, "")
	todo := mustCreateTodo(t, t.Context(), s, "Investigate the login page crash", "")
	// Bound to the same owner message under another title, the to-do is the overlap judge's to match.
	f.mu.Lock()
	f.dispatchMatch = `{"candidate":1,"proposed_evidence":"login page","existing_evidence":"login page"}`
	f.mu.Unlock()
	orig := BriefRequest{Text: "Continue related work", Conversation: "conv1", MessageID: "owner-turn"}
	f.setItems(proto.Item{ID: orig.MessageID, Role: "user", Kind: proto.KindText, Text: orig.Text})
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"owner_step": "outward"}))
	if refused {
		t.Fatalf("plan failed before the binding: %s", got)
	}
	fields := strings.Fields(got)
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "plan_") {
		t.Fatalf("no waiting plan: %s", got)
	}
	id := fields[1]
	s.briefFor(t.Context(), briefRecord{Request: &orig, StartedBy: briefByOwner}, todo, nil, 0)
	if _, err := s.startPlan(t.Context(), id, nil, false); err == nil || !strings.Contains(err.Error(), todo.ID) {
		t.Fatalf("Start accepted a new binding: %v", err)
	}
	if n := todoCount(s); n != 1 || len(f.started()) != 0 {
		t.Fatalf("Start changed state: todos=%d starts=%d", n, len(f.started()))
	}
	p, err := s.loadPlan(t.Context(), id)
	if err != nil || p.State != planOpen {
		t.Fatalf("plan did not stay open: %+v %v", p, err)
	}
}

func TestDispatchReuseAllowsSeparateWorkAndKeepsReason(t *testing.T) {
	s, f, _ := briefService(t, "")
	todo := mustCreateTodo(t, t.Context(), s, "Existing investigation", "")
	f.setItems(proto.Item{ID: "separate", TS: time.Now(), Role: "user", Kind: proto.KindText, Text: "Independently verify " + todo.ID})
	reason := "Independent validation in a separate checkout"
	got, refused := tool(t, s, "agent_start", map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "Verify the integration",
		"distinct_from": []TaskDistinctFrom{{TodoID: todo.ID, Reason: reason}}})
	if refused {
		t.Fatalf("separate work was refused: %s", got)
	}
	for _, candidate := range s.todos.todos {
		if candidate.ID != todo.ID {
			b, _ := s.briefOfTodo(candidate.ID)
			if len(b.DistinctFrom) == 1 && b.DistinctFrom[0].Reason == reason {
				return
			}
		}
	}
	t.Fatalf("separate reason was not retained: %s", got)
}

// One owner message often asks for several things. A second task from that message with another title is not the
// first one again: the overlap judge decides, as it does for any other candidate. The same message with the same
// title stays a confirmed duplicate. The first case is a real refusal: a writable fix was bound to a read-only
// investigation dispatched moments earlier from the same message, and the read-only gate then refused it.
func TestDispatchReuseSameOwnerMessageWithAnotherTitleGoesToTheJudge(t *testing.T) {
	said := "Find a way to stop the repeated password manager prompts, and fix the dispatch overlap false positives"
	s, f, _ := briefService(t, said)
	ctx := t.Context()
	request := BriefRequest{Text: said, Conversation: "conv1", MessageID: "m1"}
	first := mustCreateTodo(t, ctx, s, "Research ways to stop the repeated password manager prompts", "")
	if err := s.linkTodoAgent(ctx, first.ID, "box", "01a20000-0000-7000-8000-000000000021", "research", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if err := s.briefFor(ctx, briefRecord{Request: &request, StartedBy: briefByOwner}, first, nil, 0); err != nil {
		t.Fatal(err)
	}
	markReadonlyTodo(s, first.ID)

	fix := PlanTask{Title: "Fix the dispatch overlap false positives", Prompt: "Stop the dispatch overlap check from refusing unrelated work",
		Brief: &TaskBrief{Request: &request}}
	if err := s.checkDispatchReuse(ctx, "conv1", fix, &request); err != nil {
		t.Fatalf("planning bound a second ask from the same message to the first: %v", err)
	}
	if err := s.checkDispatchReuseForStart(ctx, "conv1", fix, &request); err != nil {
		t.Fatalf("start bound a second ask from the same message to the first: %v", err)
	}
	if m := s.deterministicTaskOverlap(ctx, "conv1", "", 0, fix, s.overlapCandidateTodos(ctx)); m != nil {
		t.Fatalf("plan Start bound a second ask from the same message to %s", m.overlap.TodoID)
	}

	// The judge still catches the first ask reworded.
	f.mu.Lock()
	f.dispatchMatch = `{"candidate":1,"proposed_evidence":"repeated password manager prompts","existing_evidence":"repeated password manager prompts"}`
	f.mu.Unlock()
	reworded := PlanTask{Title: "Look into the repeated password manager prompts", Readonly: true}
	var overlap dispatchOverlap
	if err := s.checkDispatchReuse(ctx, "conv1", reworded, &request); !errors.As(err, &overlap) || overlap.todoID != first.ID || !strings.Contains(err.Error(), "high overlap") {
		t.Fatalf("the judge's match on a reworded ask was dropped: %v", err)
	}

	// The same title from the same message needs no judge.
	f.mu.Lock()
	f.dispatchMatch = ""
	f.mu.Unlock()
	same := PlanTask{Title: first.Title, Readonly: true, Brief: &TaskBrief{Request: &request}}
	overlap = dispatchOverlap{}
	if err := s.checkDispatchReuse(ctx, "conv1", same, &request); !errors.As(err, &overlap) || overlap.todoID != first.ID || overlap.certainty != assistantwire.PlanOverlapCertaintyConfirmed {
		t.Fatalf("same message and title is no longer a confirmed duplicate: %v", err)
	}
	if m := s.deterministicTaskOverlap(ctx, "conv1", "", 0, same, s.overlapCandidateTodos(ctx)); m == nil || string(m.overlap.TodoID) != first.ID {
		t.Fatalf("plan Start lost the same message and title match: %+v", m)
	}
}

// The read-only gate at Start holds for a match the server identified itself (#29999). A match that is only the
// similarity judge's guess stays advisory once the caller has declared why the work is separate, as #29999 asked of
// suspected matches; without a declaration the guess still refuses a writable start.
func TestDispatchReuseReadonlyGateLeavesDeclaredJudgeGuessesAdvisory(t *testing.T) {
	s, f, _ := briefService(t, "")
	ctx := t.Context()
	old := seedOverlapTodo(t, s, f, "Investigate the landscape crash on login", "", "login", "/code/app", similarityReply)
	markReadonlyTodo(s, old.ID)
	task := PlanTask{Title: "Reproduce the landscape login crash on a rotated phone", Prompt: "Reproduce the landscape login crash on a rotated phone"}

	var overlap dispatchOverlap
	if err := s.checkDispatchReuseForStart(ctx, "conv1", task, nil); !errors.As(err, &overlap) || overlap.todoID != old.ID {
		t.Fatalf("an undeclared guess no longer refuses a writable start: %v", err)
	}

	task.DistinctFrom = []TaskDistinctFrom{{TodoID: old.ID, Reason: "Independent reproduction on another device"}}
	if err := s.checkDispatchReuseForStart(ctx, "conv1", task, nil); err != nil {
		t.Fatalf("a declared separation from a guessed overlap was refused by the read-only gate: %v", err)
	}

	// The owner's request names the read-only to-do: an identified match, so the declaration alone does not pass.
	named := &BriefRequest{Text: "Fix what " + old.ID + " found", Conversation: "conv1", MessageID: "m9"}
	overlap = dispatchOverlap{}
	if err := s.checkDispatchReuseForStart(ctx, "conv1", task, named); !errors.As(err, &overlap) || overlap.todoID != old.ID {
		t.Fatalf("a bare distinct_from passed the read-only gate for a named to-do: %v", err)
	}
}

// A bare distinct_from reason must not waive the read-only scope gate (#29999). Only the owner Start carrying the
// explicit override wording may pass a read-only investigation into a writable follow-up.
func TestDispatchReuseDistinctFromDoesNotBypassReadonlyGate(t *testing.T) {
	s, _, _ := briefService(t, "")
	old := mustCreateTodo(t, t.Context(), s, "Read-only investigation", "")
	s.reports.mu.Lock()
	s.reports.loaded = true
	s.reports.stages = map[string]todoStage{old.ID: {Readonly: true}}
	s.reports.mu.Unlock()

	cur, ok := s.todoNow(old.ID)
	if !ok {
		t.Fatal("todo missing")
	}
	task := PlanTask{Title: "Implement the fix", Readonly: false,
		DistinctFrom: []TaskDistinctFrom{{TodoID: old.ID, Reason: "read-only vs code changes"}}}

	// Planning keeps the #18725 contract: a distinct declaration may draw the writable follow-up plan.
	if err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, cur, false, "", false, false, true); err != nil {
		t.Fatalf("planning should allow a distinct_from separation: %v", err)
	}

	// Execution/Start: the declaration is covered, but the stronger readonly gate still refuses.
	err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, cur, false, "", false, true, true)
	var overlap dispatchOverlap
	if !errors.As(err, &overlap) || overlap.todoID != old.ID {
		t.Fatalf("bare distinct_from bypassed the readonly gate at start: %v", err)
	}

	// The owner Start override wording is the one explicit escape.
	task.DistinctFrom[0].Reason = ownerOverlapOverrideReason
	ownerCtx := context.WithValue(t.Context(), ownerStartKey{}, true)
	if err := s.checkMatchedDispatchReuseAt(ownerCtx, "conv1", 0, task, cur, false, "", false, true, true); err != nil {
		t.Fatalf("owner Start override should pass: %v", err)
	}

	// A writable task that stays read-only does not hit the mismatch gate.
	task.Readonly = true
	if err := s.checkMatchedDispatchReuseAt(t.Context(), "conv1", 0, task, cur, false, "", false, true, true); err != nil {
		t.Fatalf("same read-only scope should not refuse: %v", err)
	}
}

func TestDispatchReuseLeavesWeakMatchesAdvisory(t *testing.T) {
	s, f, _ := briefService(t, "Check the same project for a different regression")
	old := mustCreateTodo(t, t.Context(), s, "Fix the login crash", "")
	if err := s.linkTodoAgent(t.Context(), old.ID, "box", "01a20000-0000-7000-8000-000000000009", "login", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	got, refused := tool(t, s, "task_plan", briefTask(map[string]any{"title": "Check a separate payment regression"}))
	if refused {
		t.Fatalf("same directory blocked separate work: %s", got)
	}
	if len(f.started()) == 0 && !strings.Contains(got, "Queued") && !strings.Contains(got, "Start") {
		t.Fatalf("separate work did not get a plan: %s", got)
	}
}
