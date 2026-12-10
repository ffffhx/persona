package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Both preview and commit must require an explicit terminal notification. Old
// verify cards, decisions and mixed legacy records never qualify by age.
func TestHistoricalNotificationSafety(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		change func(*acceptAsk, *Todo)
	}{
		{"deployed", func(a *acceptAsk, t *Todo) { a.Conclusion = false }},
		{"unknown", func(a *acceptAsk, t *Todo) { a.Outcome = "" }},
		{"decision", func(a *acceptAsk, t *Todo) { a.Outcome = outcomeDecide }},
		{"decision fingerprint", func(a *acceptAsk, t *Todo) { a.DecisionKey = "decision" }},
		{"safety", func(a *acceptAsk, t *Todo) { a.WhyOwner = "irreversible" }},
		{"deadline", func(a *acceptAsk, t *Todo) { a.Deadline = now }},
		{"agent reply", func(a *acceptAsk, t *Todo) { a.AgentReply = &decisionAgentReply{} }},
		{"options", func(a *acceptAsk, t *Todo) { a.Options = []DecisionOption{{Label: "proceed"}} }},
		{"deployed payload", func(a *acceptAsk, t *Todo) { a.How = "check deployment" }},
		{"unknown priority", func(a *acceptAsk, t *Todo) { t.Priority = "unknown" }},
		{"priority", func(a *acceptAsk, t *Todo) { t.Priority = "high" }},
		{"concern", func(a *acceptAsk, t *Todo) { t.Kind = db.KindConcern }},
		{"no ledger", func(a *acceptAsk, t *Todo) { t.Supervision = nil }},
		{"missing review time", func(a *acceptAsk, t *Todo) { t.Supervision.Reviews[0].At = time.Time{} }},
		{"prior epoch review", func(a *acceptAsk, t *Todo) { t.Supervision.Reviews[0].At = t.CreatedAt.Add(-time.Second) }},
		{"unknown reviewer", func(a *acceptAsk, t *Todo) { t.Supervision.Reviews[0].By = "unknown" }},
		{"mixed latest review", func(a *acceptAsk, t *Todo) { t.Supervision.Reviews[0].OwnerResponse = "hold" }},
		{"open", func(a *acceptAsk, t *Todo) { t.DoneAt = nil }},
		{"cancelled", func(a *acceptAsk, t *Todo) { t.DoneBy = db.DoneByCancelled }},
		{"reopen", func(a *acceptAsk, t *Todo) { t.ReopenedAt = &now }},
		{"different close", func(a *acceptAsk, t *Todo) { t.DoneAt = &now }},
		{"user check", func(a *acceptAsk, t *Todo) {
			t.Supervision.Reviews[0].UserCheck = true
		}},
		{"needs user", func(a *acceptAsk, t *Todo) { t.Supervision.State = reviewNeedsUser }},
		{"owner wait", func(a *acceptAsk, t *Todo) {
			t.Supervision.Waits = &OwnerWait{}
		}},
		{"pending review", func(a *acceptAsk, t *Todo) { t.Supervision.State = reviewPending }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := now.Add(-40 * 24 * time.Hour)
			a := acceptAsk{Conclusion: true, Outcome: outcomeDone, AskedAt: at}
			todo := Todo{CreatedAt: at.Add(-time.Hour), DoneBy: db.DoneByReview, DoneAt: &at, Supervision: &Supervision{Supervisor: "s", State: reviewAccepted, Reviews: []TaskReview{{At: at, Verdict: reviewAccepted}}}}
			if !unreadHistoricalNotification(&a, todo, now) {
				t.Fatal("fixture itself is ineligible")
			}
			tc.change(&a, &todo)
			if unreadHistoricalNotification(&a, todo, now) || hiddenConclusion(&a, todo, now) {
				t.Fatal("protected card eligible")
			}
		})
	}
}

func TestAcceptanceHistoryHTTPAndBacklog(t *testing.T) {
	ctx := t.Context()
	e := newBriefEnv(t)
	now := time.Now().UTC()
	seed := func(id, outcome string, days int, verified bool) historyRound {
		t.Helper()
		at := now.Add(-time.Duration(days) * 24 * time.Hour)
		sup := &Supervision{Supervisor: "s", State: reviewAccepted, Reviews: []TaskReview{{At: at, Verdict: reviewAccepted}}}
		e.s.todos.todos[id] = &Todo{ID: id, Title: id, CreatedAt: at.Add(-time.Hour), DoneAt: &at, DoneBy: db.DoneByReview, Supervision: sup}
		a := &acceptAsk{Conclusion: true, Outcome: outcome, AskedAt: at, Reason: "done", NoCard: true}
		if verified {
			a.AcceptedAt = at
			a.BySupervisor = true
		}
		e.s.accept.asks[id] = a
		return historyRound{id, at}
	}
	for i := range 151 {
		seed(fmt.Sprintf("old-%03d", i), outcomeDone, 31, false)
	}
	young := seed("recent", outcomeCannot, 8, false)
	auto := seed("supervisor", outcomeDone, 8, true)
	protected := seed("inspect", outcomeDone, 50, false)
	e.s.todos.todos[protected.ID].Supervision.Reviews[0].UserCheck = true
	seed("too-new", outcomeDone, 2, false)
	already := seed("already", outcomeDone, 31, false)
	e.s.accept.asks[already.ID].AcceptedAt = now
	// Ordinary lists fold 151 old, but still carry manual checks.
	visible := e.s.awaitingAcceptance(ctx)
	if len(visible) != 3 {
		t.Fatalf("awaiting: %+v", visible)
	}
	if _, n := e.s.snapshotUnaccepted(ctx, time.UTC); n != 3 {
		t.Fatalf("snapshot: %d", n)
	}
	if a := e.s.todoAsks(ctx); len(a) != 3 || a[protected.ID].AskedAt.IsZero() {
		t.Fatal(a)
	}
	req := func(method, path, role string, body any) (int, []byte) {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "/api/v1/acceptance/history"+path, bytes.NewReader(data))
		if role != "" {
			r.Header.Set(RoleHeader, role)
		}
		w := httptest.NewRecorder()
		e.s.ServeHTTP(w, r)
		return w.Code, w.Body.Bytes()
	}
	var preview struct {
		Items []historyItem `json:"items"`
		Min   int           `json:"min_age_days"`
		Fold  int           `json:"fold_after_days"`
	}
	code, data := req("GET", "", "", nil)
	if code != 200 || json.Unmarshal(data, &preview) != nil || len(preview.Items) != 153 || preview.Min != 7 || preview.Fold != 30 {
		t.Fatalf("preview: %d rows=%d", code, len(preview.Items))
	}
	if !preview.Items[0].Folded || !slices.ContainsFunc(preview.Items, func(i historyItem) bool { return i.ID == auto.ID && !i.Folded }) {
		t.Fatal("folding did not distinguish old/supervisor")
	}
	rows := []historyRound{preview.Items[0].historyRound, young, auto, young, protected, {young.ID, young.AskedAt.Add(time.Second)}, {"gone", now}}
	input := map[string]any{"items": rows}
	for _, role := range []string{"read", "extension"} {
		if code, _ := req("GET", "", role, nil); code != 403 {
			t.Fatalf("GET role %s: %d", role, code)
		}
		if code, _ := req("POST", "/read", role, input); code != 403 {
			t.Fatalf("POST role %s: %d", role, code)
		}
	}
	if code, _ := req("POST", "/read", "", map[string]any{"items": []historyRound{{ID: "missing-time"}}}); code != 400 {
		t.Fatalf("bad body: %d", code)
	}
	e.st.mu.Lock()
	e.st.failPut = errors.New("storage unavailable")
	e.st.mu.Unlock()
	if code, _ := req("POST", "/read", "", input); code != 503 {
		t.Fatalf("store failure: %d", code)
	}
	for _, r := range rows {
		if a := e.s.accept.asks[r.ID]; a != nil && !a.HistoryReadAt.IsZero() {
			t.Fatal("partial write")
		}
	}
	e.st.mu.Lock()
	e.st.failPut = nil
	e.st.mu.Unlock()
	mark := func(want int) {
		t.Helper()
		code, data := req("POST", "/read", "", input)
		var counts map[string]int
		if code != 200 || json.Unmarshal(data, &counts) != nil || counts["marked"] != want || counts["skipped"] != len(rows)-want {
			t.Fatalf("mark %d: %d %s", want, code, data)
		}
	}
	stale := map[string]any{"items": []historyRound{{young.ID, young.AskedAt.Add(-time.Nanosecond)}}}
	if code, data := req("POST", "/read", "", stale); code != 200 || !bytes.Contains(data, []byte(`"marked":0`)) {
		t.Fatalf("stale round: %d %s", code, data)
	}
	mark(3)
	mark(0)
	if !e.s.accept.asks[young.ID].AcceptedAt.IsZero() || !e.s.accept.asks[auto.ID].AcceptedAt.Equal(auto.AskedAt) || !e.s.accept.asks[protected.ID].HistoryReadAt.IsZero() {
		t.Fatal("task acceptance or safety changed")
	}
	if acceptCardDue(e.s.accept.asks[young.ID]) {
		t.Fatal("card still due")
	}
	e.s.accept.mu.Lock()
	e.s.accept.loaded = false
	e.s.accept.mu.Unlock()
	got, err := e.s.historyItems(ctx, now)
	if err != nil || len(got) != 150 {
		t.Fatalf("after restart: %d %v", len(got), err)
	}
}
