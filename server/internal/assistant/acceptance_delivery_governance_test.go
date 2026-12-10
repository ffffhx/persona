package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Replay through task_review itself so the Lark post, phone push, audit and default clock are all exercised.
func TestRepeatedDecisionKeepsItsDeliveryRound(t *testing.T) {
	s, f, todo, posts, _ := conclusionService(t, true)
	waitsForReview(t, s, f, todo.ID, "Choose the rollout plan.")
	review := func(note string) error {
		args := rolloutDecision()
		args["deadline"], args["reversible"], args["note"] = "2h", true, note
		_, err := reviewErr(s, todo.ID, args)
		return err
	}
	start := make(chan struct{})
	errs := make(chan error, 4)
	for range cap(errs) {
		go func() {
			<-start
			errs <- review("original evidence")
		}()
	}
	close(start)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	first := askOf(s, todo.ID)
	if first == nil {
		t.Fatal("missing decision")
	}
	if err := review("additional evidence"); err != nil {
		t.Fatal(err)
	}
	cur := askOf(s, todo.ID)
	v := todoNow(s, todo.ID).Supervision
	if !cur.AskedAt.Equal(first.AskedAt) || !cur.Deadline.Equal(first.Deadline) || len(v.Reviews) != 1 || v.Reviews[0].Note != "additional evidence" {
		t.Fatalf("replay reset the round or lost evidence: %+v %+v", cur, v.Reviews)
	}
	pushes := 0
	f.mu.Lock()
	for _, p := range f.pushes {
		if p.Todo != nil && p.Todo.ID == todo.ID {
			pushes++
		}
	}
	f.mu.Unlock()
	if n := len(cardsWith(posts(), "结论：")); n != 1 || pushes != 1 {
		t.Fatalf("Lark cards=%d, phone pushes=%d", n, pushes)
	}
	// A genuine change to the risk and options must replace the round immediately.
	if _, err := reviewErr(s, todo.ID, dropTableDecision()); err != nil {
		t.Fatal(err)
	}
	if a := askOf(s, todo.ID); !a.AskedAt.After(first.AskedAt) || a.Reversible || !a.Deadline.IsZero() {
		t.Fatalf("risk change was hidden: %+v", a)
	}
}

// A pre-upgrade open card has no fingerprint. Matching its explicit deadline preserves the
// original action/dismissal identity, including when the caller uses another UTC offset.
func TestLegacyDecisionReplayKeepsDeadline(t *testing.T) {
	s, f, todo, posts, _ := conclusionService(t, true)
	waitsForReview(t, s, f, todo.ID, "The rollout needs a decision.")
	at := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	params := func(zone *time.Location) map[string]any {
		args := rolloutDecision()
		args["deadline"], args["reversible"] = at.In(zone).Format(time.RFC3339), true
		return args
	}
	reviewTask(t, s, todo.ID, params(time.UTC))
	first := askOf(s, todo.ID)
	s.accept.mu.Lock()
	s.accept.asks[todo.ID].DecisionKey = ""
	s.accept.mu.Unlock()
	reviewTask(t, s, todo.ID, params(time.FixedZone("east", 8*60*60)))
	if cur := askOf(s, todo.ID); !cur.AskedAt.Equal(first.AskedAt) || !cur.Deadline.Equal(at) || len(cardsWith(posts(), "结论：")) != 1 {
		t.Fatalf("legacy round was replaced: %+v", cur)
	}
}

func TestTerminalConclusionReplayKeepsAcknowledgement(t *testing.T) {
	s, _, todo, posts, _ := conclusionService(t, true)
	in := conclusionInput{Outcome: outcomeCannot, Reason: "upstream unavailable"}
	if !s.askConclusion(t.Context(), todo, in) {
		t.Fatal("first card missing")
	}
	first := askOf(s, todo.ID)
	if result, err := s.acceptTry(t.Context(), todo.ID, first.MessageID); err != nil || !result.taken {
		t.Fatalf("acknowledge: %+v %v", result, err)
	}
	if s.askConclusion(t.Context(), todo, in) || len(cardsWith(posts(), "结论：")) != 1 || askOf(s, todo.ID).AcceptedAt.IsZero() {
		t.Fatal("replaying the result reopened the read receipt or posted another card")
	}
}

func TestMorningReminderBacklogSurvivesLostResponseAndReload(t *testing.T) {
	f := newFakeHub()
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	s := newServiceOn(t, f, &memStore{})
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return botReady, nil })
	if err := s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	loc := s.location(t.Context())
	now := time.Now().In(loc)
	at := time.Date(now.Year(), now.Month(), now.Day(), 11, 0, 0, 0, loc)
	lark := newCardLark(f, "还没验收", acceptSend{err: errLarkDown, lost: true})
	var ids []string
	s.todos.mu.Lock()
	for i := range 151 {
		id := fmt.Sprintf("due-%03d", i)
		ids = append(ids, id)
		s.todos.todos[id] = &Todo{ID: id, Title: id}
	}
	s.todos.mu.Unlock()
	s.accept.mu.Lock()
	if !s.loadAcceptLocked(t.Context()) {
		s.accept.mu.Unlock()
		t.Fatal("load acceptance")
	}
	for i, id := range ids {
		s.accept.asks[id] = &acceptAsk{AskedAt: at.Add(-48*time.Hour + time.Duration(i)*time.Minute), MessageID: "om_" + id, Changed: id}
	}
	s.saveAcceptLocked(t.Context())
	s.accept.mu.Unlock()
	var workers sync.WaitGroup
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			s.remindAcceptance(at)
		}()
	}
	workers.Wait()
	s.accept.mu.Lock()
	s.accept.loaded = false
	s.accept.mu.Unlock()
	s.remindAcceptance(at.Add(10 * time.Minute))
	cards, keys := lark.sent()
	if len(cards) != 1 || len(keys) != 1 || keys[0] == "" || !strings.Contains(cards[0], "due-000") {
		t.Fatalf("first burst: %d cards, keys %v", len(cards), keys)
	}
	s.remindAcceptance(at.Add(2 * time.Hour))
	cards, keys = lark.sent()
	if len(cards) != 2 || keys[0] == keys[1] || !strings.Contains(cards[1], "due-001") {
		t.Fatalf("oldest other task did not get its turn: %d cards, keys %v", len(cards), keys)
	}
	if a := askOf(s, "due-000"); !a.AcceptedAt.IsZero() || !a.RemindedAt.IsZero() {
		t.Fatal("a lost response was treated as delivered or accepted")
	}
}

func TestAcceptanceRetryBacklogPreservesDecisionAndRotates(t *testing.T) {
	f := newFakeHub()
	s := newServiceOn(t, f, &memStore{})
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return botReady, nil })
	if err := s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	asked := at.Add(-5 * time.Minute)
	asks := map[string]*acceptAsk{}
	s.todos.mu.Lock()
	for i := range 151 {
		id := fmt.Sprintf("notice-%03d", i)
		// Include already-verified conclusions whose first send failed (#9253).
		verified := i%2 == 0
		s.todos.todos[id] = &Todo{ID: id, Title: id, DoneAt: &asked, Supervision: &Supervision{State: reviewAccepted}}
		a := &acceptAsk{AskedAt: asked, Conclusion: true, Outcome: outcomeDone, Reason: id, BySupervisor: verified}
		if verified {
			a.AcceptedAt = asked
		}
		asks[id] = a
	}
	s.todos.todos["urgent"] = &Todo{ID: "urgent", Title: "owner decision", Supervision: &Supervision{State: reviewNeedsUser}}
	s.todos.mu.Unlock()
	asks["urgent"] = &acceptAsk{AskedAt: asked, Conclusion: true, Outcome: outcomeDecide, WhyOwner: whyIrreversible}
	s.accept.mu.Lock()
	s.accept.loaded, s.accept.asks = true, asks
	s.saveAcceptLocked(t.Context())
	s.accept.mu.Unlock()
	lark := newCardLark(f, "结论：", acceptSend{}, acceptSend{err: errLarkDown}, acceptSend{err: errLarkDown}, acceptSend{err: errLarkDown})
	s.retryAcceptance(at)
	cards, keys := lark.sent()
	if len(keys) != 4 || len(cards) != 1 || askOf(s, "urgent").MessageID == "" {
		t.Fatalf("first recovery tick: %d attempts, %d cards, urgent ask %+v", len(keys), len(cards), askOf(s, "urgent"))
	}
	s.accept.mu.Lock()
	s.accept.loaded = false
	s.accept.mu.Unlock()
	s.retryAcceptance(at.Add(10 * time.Minute))
	cards, keys = lark.sent()
	if len(keys) != 7 || len(cards) != 4 || askOf(s, "notice-003").MessageID == "" || askOf(s, "notice-001").MessageID != "" {
		t.Fatalf("failed cards starved other notices: keys=%v", keys)
	}
	// After the ordinary 45-minute window the original ask remains without a Lark card.
	s.retryAcceptance(at.Add(time.Hour))
	if a := askOf(s, "notice-149"); !a.NoCard || !a.AcceptedAt.IsZero() || a.MessageID != "" {
		t.Fatalf("expired delivery changed the owner's outstanding ask: %+v", a)
	}
}
