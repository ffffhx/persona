package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A review a side conversation leaves waiting (#8043, docs/assistant/unified-entry.md "Supervision"). A side
// conversation supervises what it hands out (defaultPlanSupervisor), and a task's wait for review is told once per
// review (watchSignals). When that conversation is no longer used, or its turn ended without task_review, nothing told
// anyone again: the task sat under the owner's Needs you as awaiting review for good, although the main conversation
// and the background supervisor may both review it.
//
// So a task that has waited for a side conversation's review for sideReviewAfter, while that conversation is not in a
// turn, is handed to the main conversation's follow-up: its ledger names the main conversation as its supervisor from
// then on, as it does for a task planned by a conversation that cannot be told anything (#4669), and the review is
// signalled once more, saying why. digestTo sends it to the background supervisor, or to the main conversation while
// there is none. The move is the record: a task the main conversation supervises is not looked at again, so it happens
// once, also across a restart. The origin stays: the side conversation keeps the task's card, may still review it, and
// gets the one-line notice of how it ended (taskEndedNotice).
//
// Left as they were: a leader conversation's task (its supervisor is what places it in the direction the owner set up,
// direction_tree.go, so moving it would take it out of that direction; its signals already go to the main conversation
// once the leader is gone or its direction ended), a task leader's worker (task_leader.go), and the other signals of a
// side conversation's task.

// sideReviewAfter is how long a task may wait for a side conversation's review before the review is handed to the
// main conversation's follow-up.
var sideReviewAfter = 30 * time.Minute

// isFreshRunConversation reports whether sid is an ephemeral conversation created for a recurring scheduled task
// with FreshEachRun enabled. Such runs are replaced on the next firing and must not remain permanent task supervisors.
func (s *Service) isFreshRunConversation(ctx context.Context, sid string) bool {
	if sid == "" {
		return false
	}
	taskRef := ""
	b := &s.origins
	b.mu.Lock()
	if s.originsLocked(ctx) {
		if o := b.m[sid]; o != nil && o.Origin == OriginTask && o.Ref != "" {
			taskRef = o.Ref
		}
	}
	b.mu.Unlock()
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.mu.Unlock()
	for _, t := range sc.tasks {
		if !t.FreshEachRun || t.Repeat == repeatOnce {
			continue
		}
		if t.RunSessionID == sid || (taskRef != "" && t.ID == taskRef) {
			return true
		}
	}
	return false
}

// handOverUnreviewed, from the supervision loop's watch (superviseWatch): tasks that waited for a side conversation's
// review past sideReviewAfter, or became orphaned under an away/ephemeral side supervisor, go to the main
// conversation's follow-up (handOverReview / handOverOrphan).
func (s *Service) handOverUnreviewed(ctx context.Context, now time.Time) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" {
		return
	}
	away := map[string]bool{}  // each side conversation is asked after once
	fresh := map[string]bool{} // whether a side conversation is an ephemeral fresh_each_run chat
	isFresh := func(side string) bool {
		if v, ok := fresh[side]; ok {
			return v
		}
		v := s.isFreshRunConversation(ctx, side)
		fresh[side] = v
		return v
	}
	isAway := func(side string) bool {
		if v, ok := away[side]; ok {
			return v
		}
		v := s.conversationAway(ctx, cfg, side)
		away[side] = v
		return v
	}
	for _, t := range s.todosOf(ctx, "*") {
		v := t.Supervision
		if v == nil || t.DoneAt != nil {
			continue
		}
		side := v.Supervisor
		if !s.sideSupervisor(ctx, cfg, side) {
			continue
		}
		switch st := v.state(t); st {
		case reviewPending:
			if !isFresh(side) && now.Sub(v.UpdatedAt) < sideReviewAfter {
				continue
			}
			if isAway(side) {
				s.handOverReview(ctx, t, side, cfg.Main, now)
			}
		case "", reviewRework:
			o, ok := s.orphanOf(t.ID)
			if !ok {
				continue
			}
			if !isFresh(side) && now.Sub(o.Since) < sideReviewAfter {
				continue
			}
			if isAway(side) {
				s.handOverOrphan(ctx, t, side, cfg.Main, o, now)
			}
		}
	}
}

// sideSupervisor: supervisor is a side conversation that supervises what it handed out: not the main conversation, a
// leader conversation, the background supervisor or a task leader's agent.
func (s *Service) sideSupervisor(ctx context.Context, cfg Settings, supervisor string) bool {
	return supervisor != "" && supervisor != cfg.Main && !s.isLeader(ctx, supervisor) && !s.isBackground(ctx, supervisor) &&
		!s.isLeaderRef(supervisor)
}

// conversationAway: conversation id of the assistant's machine is not in a turn, as far as the machine can say: it is
// archived, listed and neither working nor starting (a turn may be the review itself, and what is queued behind a turn
// goes in when it ends), it is no assistant conversation any more, or it is gone from the list. A machine that cannot
// say now says nothing: neither does a list with no assistant conversation at all, which is what the manager has from
// its start until the node has connected and listed (backgroundThere).
func (s *Service) conversationAway(ctx context.Context, cfg Settings, id string) bool {
	if s.isArchived(id) {
		return true
	}
	inTurn := func(c proto.Session) bool { return c.Assistant && !c.Archived && (c.Status == proto.StatusWorking || c.Starting) }
	if c, ok := s.session(ctx, cfg.MachineID, id); ok {
		return !inTurn(c)
	}
	if d, ok := s.device(ctx, cfg.MachineID); !ok || !d.Online || !d.Reachable {
		return false
	}
	list, err := s.sessions(ctx, cfg.MachineID)
	if err != nil {
		return false
	}
	listed := false
	for _, c := range list {
		if c.SessionID == id {
			return !inTurn(c)
		}
		listed = listed || c.Assistant
	}
	return listed
}

// handOverOrphan moves an orphaned task supervised by away/ephemeral side conversation side to conversation to (the
// main one) and re-emits sigOrphaned once so the main conversation can verify, close, or surface it to the owner.
func (s *Service) handOverOrphan(ctx context.Context, t Todo, side, to string, o TodoOrphan, now time.Time) {
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		if v.Supervisor != side {
			return false
		}
		if st := v.state(t); st != "" && st != reviewRework {
			return false
		}
		v.Supervisor = to
		return true
	})
	if err != nil {
		s.logf("task %s: hand orphaned task over to the main conversation: %v", t.ID, err)
		return
	}
	if !changed {
		return
	}
	s.logf("task %s: orphaned (%s) under side conversation %s for %s; the main conversation's follow-up takes it over",
		t.ID, o.Reason, short(side), now.Sub(o.Since).Round(time.Minute))
	g := superviseSignal{Todo: t.ID, Kind: sigOrphaned, Key: o.key, Machine: o.machine, Session: o.session,
		Detail: o.detail, Orphan: o.Reason}
	b := &s.supervise
	b.dedupMu.Lock()
	s.forgetSupervision(ctx, []superviseSignal{g}, s.webBase(ctx))
	b.mu.Lock()
	if b.sent[g.id()] == g.Key {
		delete(b.sent, g.id())
	}
	b.mu.Unlock()
	b.dedupMu.Unlock()
	s.signal(g)
}

// handOverReview makes conversation to (the main one) the supervisor of task t, which waited for side conversation
// side's review, and signals the review again: under the key of the ledger as it is now, and with what was said of it
// before forgotten, so that it is told where it goes now and, the ledger no longer naming a side conversation, only
// this once. A task reviewed, sent back to work or moved meanwhile is left alone.
func (s *Service) handOverReview(ctx context.Context, t Todo, side, to string, now time.Time) {
	var waited time.Duration
	v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		if v.Supervisor != side || v.state(t) != reviewPending {
			return false
		}
		waited = now.Sub(v.UpdatedAt)
		v.Supervisor = to
		return true
	})
	if err != nil {
		s.logf("task %s: hand its review over to the main conversation: %v", t.ID, err) // tried again at the next pass
		return
	}
	if !changed {
		return
	}
	s.logf("task %s: conversation %s left its review waiting for %s; the main conversation's follow-up takes it over",
		t.ID, short(side), waited.Round(time.Minute))
	g := superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v),
		Detail: fmt.Sprintf("派出它的对话过了 %d 分钟没验收，转给你验收", int(waited.Minutes()))} // i18n-ignore: the supervision message is the assistant's prompt
	b := &s.supervise
	b.dedupMu.Lock()
	s.forgetSupervision(ctx, []superviseSignal{g}, s.webBase(ctx)) // said to the side conversation within the window: not said here yet
	b.dedupMu.Unlock()
	s.signal(g)
}
