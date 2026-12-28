//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAutomaticPlanCardFirstSnapshotIsDispatched(t *testing.T) {
	s, f := newQuietService(t)
	seedVerifiedOwnerTurn(t, s, f, s.mainMachine(t.Context()), "conv1", "Fix login crash")
	s.mainPlansWait = false
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"box": {{Name: "codex", Agent: "codex", Source: "zshrc"}}}
	f.onStart = func(f *fakeHub, params map[string]any) {
		f.failStart = nil
		if params["codex_effort_fallback"] == proto.CodexFallbackNotify {
			f.failStart = &rpc.Error{Code: proto.CodeCodexEffortTerminal}
		}
	}
	f.mu.Unlock()
	result, err := s.toolTaskPlan(t.Context(), "conv1", planArgsWithOverrides(t, map[string]any{
		"launcher": "codex", "effort": "high", "permission": "default",
	}))
	if err != nil || !strings.Contains(result, "automatic start initiated") {
		t.Fatalf("automatic dispatch: %q %v", result, err)
	}
	items, err := s.rawFeed(t.Context(), "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var card *TaskPlan
	for _, item := range items {
		if item.Kind != feedPlan {
			continue
		}
		if card != nil {
			t.Fatal("automatic dispatch wrote more than one plan card")
		}
		card = dispatchedCardPlan(t, item)
		if card.State != planStarted || len(card.Tasks) != 1 || card.Tasks[0].TodoID == "" || card.Start != nil {
			t.Fatalf("first stored card should name the handoff without asking for Start: %+v", card)
		}
	}
	if card == nil {
		t.Fatal("automatic dispatch did not write a plan card")
	}
	waitFor(t, "Codex linked after terminal fallback", func() bool { return len(onlyTodo(s).Agents) == 1 })
	stored, err := s.loadPlan(t.Context(), card.ID)
	if err != nil || strings.Count(stored.Tasks[0].Why, i18n.T(s.lang(t.Context()), taskapp.CodexRouteNoticeKey)) != 1 {
		t.Fatalf("the stored card should note the terminal once: %+v %v", stored, err)
	}
	starts := startsOf(f)
	if len(starts) != 2 || starts[1]["codex_effort_fallback"] != proto.CodexFallbackAnnounced {
		t.Fatalf("wanted one preflight refusal and one terminal start, got %v", starts)
	}
	for _, params := range starts {
		if _, present := params["ultracode"]; present {
			t.Fatalf("unrequested ultracode reached Codex: %v", params)
		}
	}
	if card.Tasks[0].Ultracode != nil {
		t.Fatal("unrequested ultracode was recorded on the card")
	}
}

func TestDispatchedPlanCardRefreshesAnOlderItemInPlace(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Minute)
	p := &TaskPlan{ID: "plan_old", Conversation: "conv1", State: planOpen, CreatedAt: at, UpdatedAt: at,
		Tasks: []PlanTask{{Title: "Check the build", Machine: "box", Cwd: "/code/app"}}}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	item, err := s.appendFeedAt(ctx, p.Conversation, feedPlan, p.ID, map[string]any{"plan": p}, at)
	if err != nil {
		t.Fatal(err)
	}
	p.State, p.Tasks[0].TodoID = planStarted, "todo_existing"
	if ok, err := s.movePlanVersion(ctx, p, planOpen, nil); err != nil || !ok {
		t.Fatalf("save start: %v %v", ok, err)
	}
	since := url.QueryEscape(at.Add(time.Second).Format(time.RFC3339Nano))
	for _, query := range []string{"", "?since=" + since, "?paginate=1&since=" + since} {
		w := request(s, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed"+query, "")
		var body struct{ Items []FeedItem }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Items) != 1 {
			t.Fatalf("feed %q: %d %s", query, w.Code, w.Body)
		}
		got := body.Items[0]
		plan := dispatchedCardPlan(t, got)
		if got.ID != item.ID || !got.At.Equal(at) || plan.State != planStarted || plan.Tasks[0].TodoID != "todo_existing" || plan.Start != nil {
			t.Fatalf("feed %q: item %+v, plan %+v", query, got, plan)
		}
	}
}

func TestStartDispatchedPlanReturnsExistingHandoff(t *testing.T) {
	s, f := newQuietService(t)
	seedVerifiedOwnerTurn(t, s, f, s.mainMachine(t.Context()), "conv1", "Fix login crash")
	s.mainPlansWait = false
	result, err := s.toolTaskPlan(t.Context(), "conv1", planArgs(false))
	if err != nil || !strings.Contains(result, "automatic start initiated") {
		t.Fatalf("automatic dispatch: %q %v", result, err)
	}
	id := planIDRe.FindString(result)
	waitFor(t, "the first agent to link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	original := onlyTodo(s)
	for range 2 {
		w := request(s, http.MethodPost, "/api/v1/task-plans/"+id+"/start", `{"remember":true,"schedule_grant":true,"tasks":[{"title":"Wrong title","model":"invalid model id"}]}`)
		var out struct{ Plan *TaskPlan }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Plan == nil {
			t.Fatalf("stale Start: %d %s", w.Code, w.Body)
		}
		if out.Plan.State != planStarted || len(out.Plan.Tasks) != 1 || out.Plan.Tasks[0].TodoID != original.ID || out.Plan.Tasks[0].Title == "Wrong title" || out.Plan.Tasks[0].OwnerStarted || out.Plan.Start != nil {
			t.Fatalf("stale Start did not return the original handoff: %+v", out.Plan)
		}
	}
	if todoCount(s) != 1 || len(startsOf(f)) != 1 || trustedTask(s.trustCover(t.Context()), PlanTask{Machine: "box", Cwd: "/code/app"}) {
		t.Fatal("repeat Start created another handoff or remembered new trust")
	}
}

func singleHandoffCard(t *testing.T, service *Service, query string) (FeedItem, *TaskPlan) {
	t.Helper()
	feed := request(service, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed"+query, "")
	var body struct{ Items []FeedItem }
	if feed.Code != http.StatusOK || json.Unmarshal(feed.Body.Bytes(), &body) != nil {
		t.Fatalf("feed %q: %d %s", query, feed.Code, feed.Body)
	}
	cards := slices.DeleteFunc(body.Items, func(item FeedItem) bool { return item.Kind != feedPlan })
	if len(cards) != 1 {
		t.Fatalf("feed %q has %d plan cards, want one", query, len(cards))
	}
	return cards[0], dispatchedCardPlan(t, cards[0])
}

func TestAutomaticReleaseUpdatesMatchingPendingCard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changed map[string]any
		reuse   bool
	}{
		{name: "matching brief with revised prompt", reuse: true},
		// Separate work has its own title: since #20861 the same title for the same request is the same work, and
		// starting it covers the pending card.
		{name: "different criteria", changed: map[string]any{"title": "verify the separate crash path",
			"done_when": []string{"Verify a separate crash path"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := briefService(t, "Please fix the login crash and add the regression test.")
			firstArgs := briefTask(map[string]any{"readonly": false})
			waiting, isErr := tool(t, s, "task_plan", firstArgs)
			if isErr || !strings.Contains(waiting, "nothing has started") {
				t.Fatalf("pending plan: %s", waiting)
			}
			id := planID(t, waiting)
			s.mainPlansWait = false
			revision := map[string]any{"readonly": false, "prompt": "Reproduce the crash with the existing fixture and then fix it."}
			for field, value := range tc.changed {
				revision[field] = value
			}
			started, isErr := tool(t, s, "task_plan", briefTask(revision))
			if isErr || !strings.Contains(started, "automatic start initiated") || (planID(t, started) == id) != tc.reuse {
				t.Fatalf("automatic release did not handle the original card as expected: %s", started)
			}
			waitFor(t, "the released agent to link", func() bool { return len(onlyTodo(s).Agents) == 1 })
			if len(startsOf(f)) != 1 {
				t.Fatalf("unexpected starts: %d", len(startsOf(f)))
			}
			if !tc.reuse {
				old, err := s.loadPlan(t.Context(), id)
				if err != nil || old.State != planOpen {
					t.Fatalf("separate work should leave the pending card alone: %+v %v", old, err)
				}
				return
			}
			_, plan := singleHandoffCard(t, s, "")
			if plan.ID != id || plan.State != planStarted || plan.Tasks[0].TodoID != onlyTodo(s).ID || plan.Tasks[0].Prompt != revision["prompt"] {
				t.Fatalf("existing card should show the revised handoff: state %s, task %q", plan.State, plan.Tasks[0].TodoID)
			}
			w := request(s, http.MethodPost, "/api/v1/task-plans/"+id+"/start", `{"remember":true}`)
			if w.Code != http.StatusOK || todoCount(s) != 1 || len(startsOf(f)) != 1 {
				t.Fatalf("stale Start on the original card: %d %s", w.Code, w.Body)
			}
		})
	}
}

type dispatchAdmissionTestStore struct {
	Store       *repositorystore.Store
	afterCreate func()
}

func (st *dispatchAdmissionTestStore) CreateTaskPlan(ctx context.Context, plan db.TaskPlanRow) error {
	if err := st.Store.CreateTaskPlan(ctx, plan); err != nil {
		return err
	}
	st.afterCreate()
	return nil
}

func TestSamePendingWorkRetryExclusions(t *testing.T) {
	pending := PlanTask{Title: "Fix login", ReservedTodoID: "todo_reserved", automaticStartFailed: true,
		Brief:        &TaskBrief{briefRecord: briefRecord{Request: &BriefRequest{Conversation: "conv1", MessageID: "m1"}}},
		DistinctFrom: []TaskDistinctFrom{{TodoID: "todo_old", Reason: "Earlier work"}}}
	release := pending
	release.automaticStartFailed = false
	release.DistinctFrom = []TaskDistinctFrom{{TodoID: "todo_new", Reason: "Independent tests"}, {TodoID: "todo_old", Reason: "Revised reason"}}
	if !samePendingWork(pending, release) {
		t.Error("retry could not add an exclusion while retaining the old one")
	}
	pending.automaticStartFailed = false
	if samePendingWork(pending, release) {
		t.Error("a plan waiting for the owner accepted retry exclusions")
	}
	pending.automaticStartFailed = true
	release.DistinctFrom[0].TodoID = pending.ReservedTodoID
	if samePendingWork(pending, release) {
		t.Error("retry excluded the pending task itself")
	}
	release.DistinctFrom = []TaskDistinctFrom{{TodoID: "todo_new", Reason: "Independent tests"}}
	if samePendingWork(pending, release) {
		t.Error("retry dropped the original exclusion")
	}
}

func automaticAdmissionWithLateOverlap(t *testing.T, message string) (*Service, *fakeHub, *dispatchAdmissionTestStore, Todo) {
	t.Helper()
	ctx := t.Context()
	const oldSession = "existing-login-agent"
	st := &dispatchAdmissionTestStore{Store: repositorystore.New(todoTestDB(t))}
	s, f, _ := briefServiceOn(t, overrideRepos(st.Store, st), message)
	s.mainPlansWait = false
	old, err := s.createTodo(ctx, "Login compiler fix", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, old.ID, "box", oldSession, "compiler changes", "/code/other-worktree", "claude"); err != nil {
		t.Fatal(err)
	}
	old, _ = s.todoNow(old.ID)
	f.setSessions("box", proto.Session{SessionID: oldSession, MachineID: "box", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle})
	f.mu.Lock()
	f.hello.Locale, f.dispatchMatch = "en", `{}` // at first no usable answer: one that says "none" would stand (#39847)
	f.mu.Unlock()
	st.afterCreate = sync.OnceFunc(func() {
		f.mu.Lock()
		f.dispatchMatch = `{"candidate":1,"proposed_evidence":"login crash","existing_evidence":"Login compiler fix"}`
		f.mu.Unlock()
	})
	return s, f, st, old
}

func TestAutomaticAdmissionFailureAndRetrySharePlanCard(t *testing.T) {
	ctx := t.Context()
	const distinctEvidence = "Test infrastructure in a separate checkout"
	s, f, _, old := automaticAdmissionWithLateOverlap(t, "Start the login regression work in a separate checkout.")
	args := map[string]any{
		"readonly":      false,
		"out_of_bounds": []string{"Leave the compiler checkout alone."},
	}
	refusal, refused := tool(t, s, "task_plan", briefTask(args))
	if !refused || !strings.Contains(refusal, old.ID) || !strings.Contains(refusal, "Nothing was dispatched") {
		t.Fatalf("expected a post-save overlap refusal from task_plan: %t %s", refused, refusal)
	}
	if todoCount(s) != 1 || len(startsOf(f)) != 0 {
		t.Fatal("refused admission created work")
	}
	// Pre-flight overlap validation rejected admission before creating any to-do ("Nothing was dispatched").
	// It must NOT persist a red "dispatched / failed to start" card in the feed or leave an open Start card.
	items, err := s.rawFeed(ctx, "conv1", time.Time{})
	if err != nil || len(items) != 0 {
		t.Fatalf("pre-flight overlap refusal should not write a failure card: %+v %v", items, err)
	}
	pendingPath := "/api/v1/task-plans?conversation=conv1"
	if pending := listedTaskPlans(t, request(s, http.MethodGet, pendingPath, "")); len(pending) != 0 {
		t.Fatalf("failed admission should not ask for Start: %+v", pending)
	}

	s.restage(ctx, old.ID, func(stage *todoStage) { stage.Readonly = true })
	args["distinct_from"] = []TaskDistinctFrom{{TodoID: old.ID, Reason: distinctEvidence}}
	if msg, refused := tool(t, s, "task_plan", briefTask(args)); !refused || !strings.Contains(msg, "needs_user") || !strings.Contains(msg, old.ID) {
		t.Fatalf("retry did not enforce the read-only gate: %s", msg)
	}
	if items, err := s.rawFeed(ctx, "conv1", time.Time{}); err != nil || len(items) != 0 || todoCount(s) != 1 || len(startsOf(f)) != 0 {
		t.Fatalf("refused readonly overlap retry should still leave zero feed cards: %+v %v", items, err)
	}
	s.restage(ctx, old.ID, func(stage *todoStage) { stage.Readonly = false })
	args["distinct_from"] = []TaskDistinctFrom{{TodoID: old.ID, Reason: distinctEvidence + " keeps the compiler changes isolated."}}
	args["out_of_bounds"] = []string{"Leave all existing checkouts alone."}
	started, refused := tool(t, s, "task_plan", briefTask(args))
	if refused || !strings.Contains(started, "automatic start initiated") {
		t.Fatalf("retry did not start cleanly: %t %s", refused, started)
	}
	startedPlanID := planID(t, started)
	waitFor(t, "the retried Agent to link", func() bool { // and its start to finish the plan update read below
		retried, ok := todoByTitle(s, "Fix the login crash")
		return ok && len(retried.Agents) == 1 && s.taskStarting.Load() == 0
	})
	retried, _ := todoByTitle(s, "Fix the login crash")
	if todoCount(s) != 2 || len(startsOf(f)) != 1 || retried.PlanID != startedPlanID || retried.Agents[0].SessionID == old.Agents[0].SessionID {
		t.Fatalf("retry should link one new Agent to the started plan: %+v", retried)
	}

	_, plan := singleHandoffCard(t, s, "")
	if plan.ID != startedPlanID || plan.State != planStarted || plan.Start != nil || len(plan.Tasks) != 1 || plan.Tasks[0].TodoID != retried.ID || plan.Tasks[0].Error != "" {
		t.Fatalf("feed did not show a single clean dispatched card after retry: %+v", plan)
	}
	if pending := listedTaskPlans(t, request(s, http.MethodGet, pendingPath, "")); len(pending) != 0 {
		t.Fatalf("retry left a Start card: %+v", pending)
	}
}

func TestAutomaticAdmissionCancellationAfterSaveSettlesCard(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st := &dispatchAdmissionTestStore{Store: repositorystore.New(todoTestDB(t)), afterCreate: cancel}
	s, f, _ := briefServiceOn(t, overrideRepos(st.Store, st), "Start fixing the login crash.")
	s.mainPlansWait = false
	args, err := json.Marshal(briefTask(map[string]any{"readonly": false}))
	if err != nil {
		t.Fatal(err)
	}
	result := s.Tool(ctx, ToolCall{Name: "task_plan", Arguments: args, MachineID: "server", SessionID: "conv1"})
	if !result.IsError || ctx.Err() != context.Canceled {
		t.Fatalf("expected cancellation after saving the plan: %+v, %v", result, ctx.Err())
	}
	if todoCount(s) != 0 || len(startsOf(f)) != 0 {
		t.Fatal("cancelled admission created work")
	}
	w := request(s, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed", "")
	var body struct{ Items []FeedItem }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Items) != 1 || body.Items[0].Kind != feedPlan {
		t.Fatalf("expected a failure card after cancellation: %d %s", w.Code, w.Body)
	}
	p := dispatchedCardPlan(t, body.Items[0])
	if p.State != planStarted || p.Start != nil || len(p.Tasks) != 1 || p.Tasks[0].TodoID != "" || p.Tasks[0].Error == "" {
		t.Fatalf("cancelled admission left an unsettled card: %+v", p)
	}
	pending := listedTaskPlans(t, request(s, http.MethodGet, "/api/v1/task-plans?conversation=conv1", ""))
	if len(pending) != 0 {
		t.Fatalf("cancelled automatic admission should not ask for Start: %+v", pending)
	}
}

func TestAutomaticAdmissionRetriesBatchAfterSeparationCheckFails(t *testing.T) {
	ctx := t.Context()
	s, f, _, old := automaticAdmissionWithLateOverlap(t, "Investigate the login regression and update the account guide.")
	research := briefTask(nil)["tasks"].([]map[string]any)[0]
	guide := briefTask(map[string]any{"title": "Update the account guide", "goal": "Document account settings",
		"prompt": "Update the account guide.", "readonly": false, "cwd": "/code/guide"})["tasks"].([]map[string]any)[0]
	args := map[string]any{"tasks": []map[string]any{research, guide}}
	if msg, refused := tool(t, s, "task_plan", args); !refused {
		t.Fatalf("expected the admission overlap check to hold the batch: %s", msg)
	}
	feed, err := s.rawFeed(ctx, "conv1", time.Time{})
	if err != nil || len(feed) != 0 || todoCount(s) != 1 || len(startsOf(f)) != 0 {
		t.Fatalf("pre-flight overlap batch rejection should create zero feed cards and zero new work: %v, %v", feed, err)
	}
	research["distinct_from"] = []TaskDistinctFrom{{TodoID: old.ID, Reason: "Independent validation in a separate checkout"}}
	result, refused := tool(t, s, "task_plan", args)
	if refused {
		t.Fatalf("retry did not recover the batch: %t %s", refused, result)
	}
	retriedPlanID := planID(t, result)
	waitFor(t, "both Agents to start", func() bool { return len(startsOf(f)) == 2 })
	_, retried := singleHandoffCard(t, s, "")
	if retried.ID != retriedPlanID || len(retried.Tasks) != 2 || todoCount(s) != 3 {
		t.Fatalf("wrong handoff after retry: %+v", retried)
	}
	for _, item := range retried.Tasks {
		if item.Error != "" || item.TodoID == "" {
			t.Fatalf("retry left a failed or unlinked item: %+v", item)
		}
	}
}

func TestAutomaticAdmissionPreflightOverlapNoRedCardInMemory(t *testing.T) {
	ctx := t.Context()
	s, f, _ := briefService(t, "Start the login regression work and update account guide.")
	s.mainPlansWait = false
	old, err := s.createTodo(ctx, "Fix the login crash", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, old.ID, "box", "existing-login-agent", "login audit", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "existing-login-agent", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle})
	// Mark old as read-only: planning (strictReadonly=false) accepts distinct_from, then automatic
	// start admission (strictReadonly=true) rejects with a pre-flight dispatchOverlap error after savePlan.
	s.restage(ctx, old.ID, func(stage *todoStage) { stage.Readonly = true })

	research := briefTask(map[string]any{
		"readonly":      false,
		"distinct_from": []TaskDistinctFrom{{TodoID: old.ID, Reason: "Separate regression fix in its own checkout"}},
	})["tasks"].([]map[string]any)[0]
	guide := briefTask(map[string]any{"title": "Update the account guide", "goal": "Document account settings",
		"prompt": "Update the account guide.", "readonly": false, "cwd": "/code/guide"})["tasks"].([]map[string]any)[0]
	msg, refused := tool(t, s, "task_plan", map[string]any{"tasks": []map[string]any{research, guide}})
	if !refused || !strings.Contains(msg, old.ID) {
		t.Fatalf("expected pre-flight overlap refusal at start admission, got refused=%v msg=%s", refused, msg)
	}
	if feed, err := s.rawFeed(ctx, "conv1", time.Time{}); err != nil || len(feed) != 0 {
		t.Fatalf("pre-flight overlap rejection wrote a red feed card: %+v %v", feed, err)
	}
	if pending := listedTaskPlans(t, request(s, http.MethodGet, "/api/v1/task-plans?conversation=conv1", "")); len(pending) != 0 {
		t.Fatalf("dismissed pre-flight draft lingered as open Start card: %+v", pending)
	}
	if todoCount(s) != 1 || len(startsOf(f)) != 0 {
		t.Fatalf("pre-flight overlap created work: todos=%d starts=%d", todoCount(s), len(startsOf(f)))
	}

	// Once the read-only gate clears, retrying (even with a revised title) succeeds with a single clean card.
	s.restage(ctx, old.ID, func(stage *todoStage) { stage.Readonly = false })
	research["title"] = "Fix the login crash on mobile"
	started, refused := tool(t, s, "task_plan", map[string]any{"tasks": []map[string]any{research, guide}})
	if refused || !strings.Contains(started, "automatic start initiated") {
		t.Fatalf("retry failed: refused=%v out=%s", refused, started)
	}
	waitFor(t, "both retried Agents to start", func() bool { return len(startsOf(f)) == 2 })
	_, card := singleHandoffCard(t, s, "")
	if card.State != planStarted || len(card.Tasks) != 2 {
		t.Fatalf("expected single clean 2-task card after retry: %+v", card)
	}
	for _, task := range card.Tasks {
		if task.Error != "" || task.TodoID == "" {
			t.Fatalf("retried card contains unexpected error or missing todo: %+v", task)
		}
	}
}

func TestAutomaticAdmissionRealFailureStillShowsRedCardInMemory(t *testing.T) {
	ctx := t.Context()
	s, f, _ := briefService(t, "Start fixing the login crash.")
	s.mainPlansWait = false
	// Real launch failure (launcher / machine fails at agent.start) must still surface clearly as a failed start.
	f.mu.Lock()
	f.failStart = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher claude not found on box"}
	f.mu.Unlock()
	started, refused := tool(t, s, "task_plan", briefTask(map[string]any{"readonly": false}))
	if refused || !strings.Contains(started, "automatic start initiated") {
		t.Fatalf("expected dispatch to enter start phase: refused=%v out=%s", refused, started)
	}
	waitFor(t, "real start failure recorded on todo", func() bool {
		return todoCount(s) == 1 && onlyTodo(s).StartError != ""
	})
	if td := onlyTodo(s); td.StartError == "" || strings.Contains(td.StartError, "overlaps") {
		t.Fatalf("expected real launcher failure on todo, got err=%q", td.StartError)
	}
	// Pre-admission real failure (e.g. context deadline exceeded via recordAutomaticStartFailure) must also still
	// persist a visible planStarted failure card.
	p := &TaskPlan{
		ID: "plan_real_timeout", Conversation: "conv1", State: planOpen,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		Tasks: []PlanTask{{Title: "Timeout task", Machine: "box", Cwd: "/code/app"}},
	}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	s.recordAutomaticStartFailure(ctx, p, nil, context.DeadlineExceeded)
	loaded, err := s.loadPlan(ctx, p.ID)
	if err != nil || loaded.State != planStarted || len(loaded.Tasks) != 1 || loaded.Tasks[0].Error == "" {
		t.Fatalf("real automatic start failure did not record failure card: %+v %v", loaded, err)
	}
}
