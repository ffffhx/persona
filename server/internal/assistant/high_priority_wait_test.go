//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func highWaitRuntimeTodo(id string, since time.Time) Todo {
	return Todo{ID: id, Title: "Ship the release", Priority: db.PriorityHigh, CreatedAt: since.Add(-time.Hour),
		UpdatedAt: since, Phase: assistantwire.TaskPhaseWaiting,
		WaitState: &assistantwire.TaskWaitState{Reason: "the deploy window opens tonight"}, runtimeAt: since}
}

func highWaitParkedTodo(id string, parks ...time.Time) Todo {
	v := &Supervision{State: reviewParked}
	for _, at := range parks {
		v.Reviews = append(v.Reviews, TaskReview{At: at, Verdict: reviewParked})
	}
	return Todo{ID: id, Title: "Ship the release", Priority: db.PriorityHigh, CreatedAt: parks[0].Add(-time.Hour),
		UpdatedAt: parks[len(parks)-1], Supervision: v}
}

func TestHighPriorityWaitDueOnlyForHighPriorityWaitsPastThreshold(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	done := now.Add(-time.Minute)
	someday := now.Add(24 * time.Hour)
	for _, tc := range []struct {
		name string
		edit func(*Todo)
		age  time.Duration
		want bool
	}{
		{"high priority runtime wait past 30 minutes", nil, 31 * time.Minute, true},
		{"exactly at the threshold", nil, highPriorityWaitAfter, true},
		{"still inside the threshold", nil, 29 * time.Minute, false},
		{"normal priority", func(t *Todo) { t.Priority = "" }, 2 * time.Hour, false},
		{"low priority", func(t *Todo) { t.Priority = db.PriorityLow }, 2 * time.Hour, false},
		{"working, not waiting", func(t *Todo) { t.Phase, t.WaitState = assistantwire.TaskPhaseWorking, nil }, 2 * time.Hour, false},
		{"done", func(t *Todo) { t.DoneAt = &done }, 2 * time.Hour, false},
		{"someday", func(t *Todo) { t.SomedayUntil = &someday }, 2 * time.Hour, false},
		{"personal item", func(t *Todo) { t.ItemType = db.ItemTypePersonal }, 2 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := highWaitRuntimeTodo("todo_high_wait", now.Add(-tc.age))
			if tc.edit != nil {
				tc.edit(&task)
			}
			_, minutes, got := highPriorityWaitDue(task, now)
			if got != tc.want {
				t.Fatalf("due = %v, want %v", got, tc.want)
			}
			if got && minutes != int(tc.age.Minutes()) {
				t.Fatalf("minutes = %d, want %d", minutes, int(tc.age.Minutes()))
			}
		})
	}
}

func TestHighPriorityWaitStretchKey(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	first := now.Add(-3 * time.Hour)

	// Parking the same wait again, as a supervisor does after the wake, stays in the same stretch.
	parked := highWaitParkedTodo("todo_parked", first)
	_, key, ok := highPriorityWaitPhase(parked)
	if !ok {
		t.Fatal("a parked high-priority to-do is not read as waiting")
	}
	reparked := highWaitParkedTodo("todo_parked", first, now.Add(-time.Hour))
	since, again, ok := highPriorityWaitPhase(reparked)
	if !ok || again != key || !since.Equal(first) {
		t.Fatalf("re-park changed the stretch: key %q -> %q, since %v", key, again, since)
	}

	// Work between two parks starts a new stretch.
	resumed := highWaitParkedTodo("todo_parked", first)
	resumed.Supervision.Reviews = append(resumed.Supervision.Reviews,
		TaskReview{At: now.Add(-2 * time.Hour), Verdict: reviewRework},
		TaskReview{At: now.Add(-time.Hour), Verdict: reviewParked})
	since, next, ok := highPriorityWaitPhase(resumed)
	if !ok || next == key || !since.Equal(now.Add(-time.Hour)) {
		t.Fatalf("a park after rework kept the old stretch: key %q, since %v", next, since)
	}

	// A park placed on top of an earlier reported wait keeps the reported wait's stretch.
	reported := highWaitRuntimeTodo("todo_reported", first)
	_, runtimeKey, _ := highPriorityWaitPhase(reported)
	reported.Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{At: now.Add(-time.Hour), Verdict: reviewParked}}}
	if _, both, _ := highPriorityWaitPhase(reported); both != runtimeKey {
		t.Fatalf("park on top of a reported wait changed the stretch: %q -> %q", runtimeKey, both)
	}

	// The structured waiting-on state is keyed by its own words, not by the to-do's update time.
	structured := Todo{ID: "todo_structured", Priority: db.PriorityHigh, CreatedAt: first, UpdatedAt: first,
		WaitingKind: db.WaitingKindExternal, WaitingOn: "the vendor's reply"}
	_, a, ok := highPriorityWaitPhase(structured)
	if !ok {
		t.Fatal("a structured waiting-on state is not read as waiting")
	}
	structured.UpdatedAt = now.Add(-time.Minute)
	if _, b, _ := highPriorityWaitPhase(structured); a != b {
		t.Fatalf("a bookkeeping update changed the stretch: %q -> %q", a, b)
	}
	structured.WaitingOn = "the bank's reply"
	if _, c, _ := highPriorityWaitPhase(structured); a == c {
		t.Fatal("a different wait kept the old stretch")
	}
}

func TestHighPriorityWaitWorkingAgents(t *testing.T) {
	released := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	parent := Todo{ID: "todo_parent", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s1"}}}
	child := Todo{ID: "todo_child", PartOf: "todo_parent", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s2"}}}
	other := Todo{ID: "todo_other", Agents: []TodoAgent{{MachineID: "mac", SessionID: "s3"}}}
	under := highPriorityWaitUnder(parent, []Todo{parent, child, other})
	if len(under) != 2 || under[0].ID != "todo_parent" || under[1].ID != "todo_child" {
		t.Fatalf("under = %+v, want the to-do and its child only", under)
	}
	reached := map[string]bool{"todo_parent": true, "todo_child": true}
	for _, tc := range []struct {
		name            string
		sessions        []proto.Session
		reached         map[string]bool
		working, known  bool
		releaseChildren bool
	}{
		{"all stopped", []proto.Session{{SessionID: "s1"}, {SessionID: "s2"}}, reached, false, true, false},
		{"own agent working", []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}, reached, true, true, false},
		{"child agent working", []proto.Session{{SessionID: "s2", State: proto.StateWorking}}, reached, true, true, false},
		{"starting counts as working", []proto.Session{{SessionID: "s1", Starting: true}}, reached, true, true, false},
		{"background that only waits is not work", []proto.Session{{SessionID: "s1", State: proto.StateWorking, BackgroundWorking: true, BackgroundWaiting: true}}, reached, false, true, false},
		{"another task's agent does not count", []proto.Session{{SessionID: "s3", Status: proto.StatusWorking}}, reached, false, true, false},
		{"released agent does not count", []proto.Session{{SessionID: "s2", Status: proto.StatusWorking}}, reached, false, true, true},
		{"unreachable machine is unknown", nil, map[string]bool{"todo_parent": true}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tasks := []Todo{parent, child}
			if tc.releaseChildren {
				c := child
				c.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s2", ReleasedAt: &released}}
				tasks = []Todo{parent, c}
			}
			working, known := todosHaveWorkingAgent(tasks, map[string][]proto.Session{"mac": tc.sessions}, tc.reached)
			if working != tc.working || known != tc.known {
				t.Fatalf("working, known = %v, %v; want %v, %v", working, known, tc.working, tc.known)
			}
		})
	}
}

func queuedHighPriorityWaitSignal(s *Service, id string) (superviseSignal, bool) {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	g, ok := s.supervise.pending[id+"|"+sigHighPriorityWait]
	return g, ok
}

func resetHighPriorityWaitSweep(s *Service) {
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastHighPriorityWaitSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
}

func TestHighPriorityWaitSweepWakesSupervisorOncePerStretch(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	now := time.Now().UTC()
	task := highWaitParkedTodo("todo_high_parked", now.Add(-40*time.Minute))
	fresh := highWaitParkedTodo("todo_high_fresh", now.Add(-10*time.Minute))
	normal := highWaitParkedTodo("todo_normal_parked", now.Add(-40*time.Minute))
	normal.Priority = ""
	s, _ := newQuietServiceOn(t, st)
	for _, td := range []Todo{task, fresh, normal} {
		installStaleTestTodo(s, td)
	}

	s.sweepHighPriorityWaits(ctx, now)
	first, ok := queuedHighPriorityWaitSignal(s, task.ID)
	if !ok {
		t.Fatalf("no wake for a high-priority to-do parked 40 minutes with no Agent: %+v", s.supervise.pending)
	}
	if first.Minutes != 40 || first.Key == "" {
		t.Fatalf("signal = %+v, want 40 minutes and a stretch key", first)
	}
	if _, ok := queuedHighPriorityWaitSignal(s, fresh.ID); ok {
		t.Fatal("woke for a wait still inside 30 minutes")
	}
	if _, ok := queuedHighPriorityWaitSignal(s, normal.ID); ok {
		t.Fatal("woke for a normal-priority to-do")
	}

	// A later sweep of the same stretch carries the same key.
	resetHighPriorityWaitSweep(s)
	s.sweepHighPriorityWaits(ctx, now.Add(2*time.Minute))
	if again, _ := queuedHighPriorityWaitSignal(s, task.ID); again.Key != first.Key {
		t.Fatalf("repeat sweep changed the stretch key %q -> %q", first.Key, again.Key)
	}

	// Told once: the acknowledged stretch is not told again, also after the digest window and a manager restart.
	entry := prompts.SuperviseEntry{ID: task.ID, Kind: sigHighPriorityWait}
	out, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now)
	if err != nil || len(out) != 1 || len(kept) != 1 {
		t.Fatalf("first reservation = %d/%d, %v", len(out), len(kept), err)
	}
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, kept)
	s.supervise.dedupMu.Unlock()
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now.Add(3*time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("the same stretch was told again: %d, %v", len(out), err)
	}
	restarted, _ := newQuietServiceOn(t, st)
	installStaleTestTodo(restarted, task)
	restarted.sweepHighPriorityWaits(ctx, now.Add(4*time.Hour))
	rescanned, ok := queuedHighPriorityWaitSignal(restarted, task.ID)
	if !ok || rescanned.Key != first.Key {
		t.Fatalf("restart changed the stretch key %q -> %q", first.Key, rescanned.Key)
	}
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{rescanned}, now.Add(4*time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("restart repeated an acknowledged stretch: %d, %v", len(out), err)
	}

	// A new stretch of waiting is told again.
	next := first
	next.Key = "wait@later"
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{next}, now.Add(5*time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("a new stretch was suppressed by the old one: %d, %v", len(out), err)
	}
}

func TestHighPriorityWaitDigestEntryDropsEndedWait(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	task := highWaitParkedTodo("todo_high_parked", now.Add(-40*time.Minute))
	s, _ := newQuietServiceOn(t, &memStore{})
	installStaleTestTodo(s, task)
	s.sweepHighPriorityWaits(ctx, now)
	g, ok := queuedHighPriorityWaitSignal(s, task.ID)
	if !ok {
		t.Fatal("no queued wake")
	}
	e, ok, retry := s.highPriorityWaitDigestEntry(ctx, g, "")
	if !ok || retry || e.Kind != sigHighPriorityWait || e.Minutes < 40 {
		t.Fatalf("entry = %+v, ok %v, retry %v", e, ok, retry)
	}

	// The wait ended before delivery: the queued wake is moot.
	working := task
	working.Supervision = &Supervision{}
	installStaleTestTodo(s, working)
	if _, ok, retry := s.highPriorityWaitDigestEntry(ctx, g, ""); ok || retry {
		t.Fatalf("a wake for an ended wait was kept: ok %v, retry %v", ok, retry)
	}
}

func TestHighPriorityWaitPromptAsksForIndependentParts(t *testing.T) {
	got := prompts.RenderSupervise(prompts.Supervise{Entries: []prompts.SuperviseEntry{{
		ID: "todo_high_parked", Title: "Ship the release", Kind: sigHighPriorityWait, Minutes: 45,
		Detail: "the deploy window opens tonight"}}})
	for _, want := range []string{
		"signal=high_priority_wait",
		"waiting for 45 minutes",
		"no Agent is working under it",
		"does not depend on the blocker and has not been dispatched yet",
		"reminded only once",
		"the deploy window opens tonight",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("supervision message lacks %q:\n%s", want, got)
		}
	}
}

func TestHighPriorityWaitIsToldInAllModeOnly(t *testing.T) {
	g := superviseSignal{Todo: "todo_high_parked", Kind: sigHighPriorityWait, Key: "wait@a"}
	if !supervisionSignalAllowed(supervisionModeAll, g) {
		t.Fatal("the all mode dropped the wake")
	}
	if supervisionSignalAllowed(supervisionModeOff, g) {
		t.Fatal("the off mode sent the wake")
	}
	if !g.userLevel() {
		t.Fatal("the wake is not user-level in a side conversation")
	}
}
