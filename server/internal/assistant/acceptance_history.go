package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	historyMinDays    = 7
	historyFoldDays   = 30
	historyBatchLimit = 1000
)

// Only the affirmative notification shape from askConclusion may leave the
// owner's queue. In particular an empty outcome is a deployed verification,
// and accepting a decision can send a command to the task's agent.
func historicalNotification(a *acceptAsk, t Todo) bool {
	if a == nil || !a.Conclusion || a.AskedAt.IsZero() || (a.Outcome != outcomeDone && a.Outcome != outcomeCannot) ||
		t.CreatedAt.IsZero() || t.DoneAt == nil || t.DoneAt.Before(resultEpoch(t)) || t.DoneAt.After(a.AskedAt) || (t.DoneBy != db.DoneByReview && t.DoneBy != db.DoneByAuto) ||
		t.CancelledAt != nil || t.StartError != "" || t.Kind != "" || (t.Priority != "" && t.Priority != "low") ||
		acceptAskStale(a, t) || acceptAskEnded(a, t) {
		return false
	}
	v := t.Supervision
	if v == nil || v.Supervisor == "" || v.State != reviewAccepted || v.Waits != nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	if r.Verdict != reviewAccepted || r.UserCheck || (r.By != "" && r.By != reviewerJudge) ||
		r.At.IsZero() || r.At.Before(resultEpoch(t)) || r.At.After(a.AskedAt) ||
		r.WhyOwner != "" || r.Deadline != nil || r.Reversible != nil || len(r.Options) > 0 ||
		r.Recommend != "" || r.CostOfWaiting != "" || r.OwnerResponse != "" ||
		!r.RestateAt.IsZero() || !r.RecheckAt.IsZero() || !r.OwnerResponseAt.IsZero() ||
		!r.Until.IsZero() || r.WaitingOn != "" || r.Parks != 0 || !r.DueAt.IsZero() ||
		r.Evidence != nil || r.Reply != nil || r.Decided != "" || !r.DecidedTold.IsZero() || r.HoldReleased {
		return false
	}
	// Reject mixed legacy records even when their verdict alone looks safe.
	return a.DecisionKey == "" && a.ReminderAttemptAt.IsZero() && a.WhyOwner == "" && a.Recommend == "" && len(a.Options) == 0 && a.Deadline.IsZero() &&
		a.How == "" && a.Changed == "" && a.CostOfWaiting == "" && a.AgentReply == nil &&
		a.From == nil && a.Stands == "" && a.RecheckAt.IsZero() && a.DueAt.IsZero() &&
		a.RaisedAt.IsZero() && a.PushedAt.IsZero() && a.RaisedBy == "" && a.Response == "" &&
		a.Chosen == "" && !a.ByDefault && !a.ByAssistant && !a.Reversible && !a.ForBriefing
}

func hiddenConclusion(a *acceptAsk, t Todo, now time.Time) bool {
	return historicalNotification(a, t) && (!a.HistoryReadAt.IsZero() || now.Sub(a.AskedAt) >= historyFoldDays*24*time.Hour)
}

func unreadHistoricalNotification(a *acceptAsk, t Todo, now time.Time) bool {
	return historicalNotification(a, t) && a.HistoryReadAt.IsZero() && (a.AcceptedAt.IsZero() || a.BySupervisor) &&
		now.Sub(a.AskedAt) >= historyMinDays*24*time.Hour
}

type historyRound struct {
	ID      string    `json:"id"`
	AskedAt time.Time `json:"asked_at"`
}

type historyItem struct {
	historyRound
	Title   string `json:"title"`
	Outcome string `json:"outcome"`
	Folded  bool   `json:"folded"`
	Reason  string `json:"reason,omitempty"`
	Link    string `json:"link,omitempty"`
}

func (s *Service) annotateHiddenConclusions(ctx context.Context, todos []listedTodo, now time.Time) {
	s.accept.mu.Lock()
	defer s.accept.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return
	}
	for i := range todos {
		a := s.accept.asks[todos[i].ID]
		if hiddenConclusion(a, todos[i].Todo, now) {
			todos[i].ConclusionHiddenRound = a.AskedAt.UTC().Format(time.RFC3339Nano)
		}
	}
}

func (s *Service) historyItems(ctx context.Context, now time.Time) ([]historyItem, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	s.accept.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		s.accept.mu.Unlock()
		return nil, errAcceptStore
	}
	s.todos.mu.RLock()
	items := []historyItem{}
	ids := []string{}
	for id, a := range s.accept.asks {
		t := s.todos.todos[id]
		if t != nil && unreadHistoricalNotification(a, *t, now) {
			items = append(items, historyItem{historyRound: historyRound{id, a.AskedAt}, Title: t.Title, Outcome: a.Outcome, Folded: hiddenConclusion(a, *t, now), Reason: a.Reason, Link: a.Link})
			ids = append(ids, id)
		}
	}
	s.todos.mu.RUnlock()
	s.accept.mu.Unlock()

	// An owner who read this exact conclusion in the task detail already saw
	// it. A sibling result (even identical text) is a different publication.
	if st, ok := s.store().(taskResultStore); ok && len(ids) > 0 {
		results, err := st.CurrentTaskResults(ctx, ids)
		if err != nil {
			return nil, err
		}
		items = slices.DeleteFunc(items, func(i historyItem) bool {
			return slices.ContainsFunc(results[i.ID], func(r db.TaskResult) bool {
				return r.Seen && r.AskRound == i.AskedAt.UTC().Format(time.RFC3339Nano)
			})
		})
	}
	slices.SortFunc(items, func(a, b historyItem) int {
		if c := a.AskedAt.Compare(b.AskedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items, nil
}

// Freeze the task state and book round until the single durable write commits.
// A replay, a newer round, an owner check or a changed decision is skipped.
func (s *Service) readHistory(ctx context.Context, items []historyRound, now time.Time) (int, error) {
	if s.store() == nil {
		return 0, errAcceptStore
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return 0, err
	}
	s.accept.mu.Lock()
	defer s.accept.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return 0, errAcceptStore
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	rounds := map[string]string{}
	for _, item := range items {
		a, t := s.accept.asks[item.ID], s.todos.todos[item.ID]
		if t != nil && unreadHistoricalNotification(a, *t, now) && a.AskedAt.Equal(item.AskedAt) {
			rounds[item.ID] = a.AskedAt.UTC().Format(time.RFC3339Nano)
			a.HistoryReadAt = now.UTC()
		}
	}
	if len(rounds) == 0 {
		return 0, nil
	}
	var err error
	if st, ok := s.store().(interface {
		ReadAcceptanceHistory(context.Context, any, map[string]string) error
	}); ok {
		err = st.ReadAcceptanceHistory(ctx, s.accept.asks, rounds)
	} else {
		err = s.saveAcceptErrLocked(ctx)
	}
	if err != nil {
		for id := range rounds {
			s.accept.asks[id].HistoryReadAt = time.Time{}
		}
		return 0, err
	}
	return len(rounds), nil
}

func (s *Service) acceptanceHistoryRoutes() {
	s.handle("GET /api/v1/acceptance/history", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("owner role required"))
			return
		}
		items, err := s.historyItems(r.Context(), time.Now())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errAcceptStore)
			return
		}
		apierr.WriteJSON(w, map[string]any{"items": items, "min_age_days": historyMinDays, "fold_after_days": historyFoldDays})
	})
	s.handle("POST /api/v1/acceptance/history/read", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("owner role required"))
			return
		}
		var in struct {
			Items []historyRound `json:"items"`
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		d.DisallowUnknownFields()
		if err := d.Decode(&in); err != nil || d.Decode(new(any)) != io.EOF || len(in.Items) == 0 || len(in.Items) > historyBatchLimit {
			apierr.Write(w, http.StatusBadRequest, errors.New("provide 1 to 1000 exact card rounds"))
			return
		}
		for _, item := range in.Items {
			if item.ID == "" || item.AskedAt.IsZero() {
				apierr.Write(w, http.StatusBadRequest, errors.New("id and asked_at required"))
				return
			}
		}
		marked, err := s.readHistory(r.Context(), in.Items, time.Now())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errAcceptStore)
			return
		}
		if marked > 0 {
			s.askChanged(r.Context())
		}
		apierr.WriteJSON(w, map[string]int{"marked": marked, "skipped": len(in.Items) - marked})
	})
}
