package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type taskResultStore interface {
	PublishTaskResult(context.Context, string, time.Time, string, time.Time, db.TaskResult) error
	CurrentTaskResults(context.Context, []string) (map[string][]db.TaskResult, error)
	ReadTaskResult(context.Context, string, string) (bool, error)
}

func resultEpoch(t Todo) time.Time {
	if t.ReopenedAt != nil {
		return *t.ReopenedAt
	}
	return t.CreatedAt
}

// Record this agent before whole-task settlement checks its siblings. A
// transcript replay uses the same answer item even if the native turn ID arrives later.
func (s *Service) publishAgentResult(ctx context.Context, t Todo, machine, sid string) {
	st, ok := s.store().(taskResultStore)
	if !ok {
		return
	}
	row, ok := s.session(ctx, machine, sid)
	if !ok || row.Starting || row.State == proto.StateNeedsYou || row.State == proto.StateWorking && !row.BackgroundWorking || row.AwaitsReply || row.PendingInteractions > 0 || row.TurnError != "" {
		return
	}
	items, ok := s.lastTurnItems(ctx, machine, sid)
	_, ended := turnEndOf(items)
	if !ok || (!ended && row.State != proto.StateIdle && row.State != proto.StateUnread) || taskTurnAwaitingAnswer(items) {
		return
	}
	if _, side := taskTurnSource(t, items); side != "" {
		return
	}
	if text, _ := turnError(row); text != "" {
		return
	}
	it, found := resultAnswer(items)
	if !found || it.TS.Before(resultEpoch(t)) {
		return
	}
	for _, a := range t.Agents {
		if a.MachineID == machine && a.SessionID == sid && (a.StartError != "" || it.TS.Before(a.LinkedAt)) {
			return
		}
	}
	now, ok := s.session(ctx, machine, sid)
	if !ok || !sameTurnRow(now, row) {
		return
	}
	source := answerIdentity(t.ID, machine, sid, it, items)
	if source == "" {
		return // the durable feed publication will allocate the identity
	}
	result := db.TaskResult{Text: it.Text, Machine: machine, Session: sid, Item: it.ID}
	if err := st.PublishTaskResult(ctx, t.ID, resultEpoch(t), source, it.TS, result); err != nil {
		s.logf("publish result for %s: %v", t.ID, err)
	}
}

func answerIdentity(todo, machine, session string, answer proto.Item, items []proto.Item) string {
	key := answer.ID
	if key == "" {
		if prompt := turnOpen(items); prompt != "" {
			key = "prompt:" + prompt
		} else if end, named := turnEndOf(items); named {
			key = "turn:" + end.Key
		} else if !answer.TS.IsZero() {
			// The transcript item's own publication and contents survive summary refreshes.
			key = "answer:" + answer.TS.UTC().Format(time.RFC3339Nano) + "\x00" + answer.Text
		}
	}
	return receiptID(todo, taskTurn{Machine: machine, Session: session, Key: key})
}

func resultAnswer(items []proto.Item) (proto.Item, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind == proto.KindText && it.Role == "assistant" && strings.TrimSpace(it.Text) != "" {
			return it, true
		}
	}
	return proto.Item{}, false
}

func (s *Service) listTaskResults(ctx context.Context, list []listedTodo) error {
	st, ok := s.store().(taskResultStore)
	if !ok {
		return nil // a memory-only manager cannot confirm durable reads
	}
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	results, err := st.CurrentTaskResults(ctx, ids)
	if err != nil {
		return err
	}
	for i := range list {
		r := results[list[i].ID]
		if r == nil {
			r = []db.TaskResult{}
		}
		list[i].TaskResults = &r
	}
	return nil
}

func (s *Service) readTaskResult(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role"))
		return
	}
	st, ok := s.store().(taskResultStore)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("result storage unavailable"))
		return
	}
	id := r.PathValue("result")
	found, err := st.ReadTaskResult(r.Context(), r.PathValue("id"), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if !found {
		apierr.Write(w, http.StatusNotFound, errors.New("task result not found"))
		return
	}
	s.todosChanged(r.Context())
	apierr.WriteJSON(w, map[string]string{"result_id": id})
}
