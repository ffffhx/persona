package assistant

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Needs-you alerts (rules and copy: inboxcontext/needs_you_alert.go). After every inbox change the items that entered
// "Needs you" are decided once for the messages they hold: the decision and its reason go on the item's handling
// chain (ChainAlert) and into its marker, so the same item and messages are never decided twice, across restarts too.
//
// The mode comes from the assistant's environment, off unless set, so that a rollout can record for a while before
// it alerts anybody: PERSONA_INBOX_NEEDS_YOU_ALERT is "record" (decide and write the chain, alert nobody) or "on".
// PERSONA_INBOX_NEEDS_YOU_ALERT_QUIET is the owner's do-not-alert list: the ids of the senders and chats that never
// alert (external contacts, bots a connector hands over as direct chats; inboxcontext.ParseNeedsYouAlertQuietList).
// They are recorded and stay quiet.

// ChainAlert is the chain entry of a needs-you alert decision: alerted, held, failed, or not alerted and why. Drawn
// from its text with a generic icon by apps that do not know the kind.
const ChainAlert = "alert"

const (
	inboxNeedsYouAlertEnv      = "PERSONA_INBOX_NEEDS_YOU_ALERT"
	inboxNeedsYouAlertQuietEnv = "PERSONA_INBOX_NEEDS_YOU_ALERT_QUIET"
)

// inboxNeedsYouAlert is an item's alert marker (InboxItem.NeedsYouAlert): the decision made for the messages up to
// Of. AlertedAt is when the item last alerted the owner (carried over from the marker before while that alert keeps
// it quiet), Handled that the owner was seen to deal with the item since (read it, or filed it). Kept, not listed.
type inboxNeedsYouAlert struct {
	Of             string    `json:"of"`
	Reason         string    `json:"reason"`  // an inboxcontext.NeedsYouAlert… reason
	Outcome        string    `json:"outcome"` // skipped, recorded, pending, sent, held or failed
	NotificationID string    `json:"notification_id,omitempty"`
	At             time.Time `json:"at"`
	AlertedAt      time.Time `json:"alerted_at,omitzero"`
	Handled        bool      `json:"handled,omitempty"`
}

// inboxNeedsYouAlertPasses counts the passes under way, for whoever must see them finished (the tests).
var inboxNeedsYouAlertPasses sync.WaitGroup

// alertInboxNeedsYou starts a pass over the inbox after a change (inboxChanged). It never holds its caller up: the
// pass runs on its own goroutine, and passes that overlap decide each item once (the marker is set under b.mu).
func (s *Service) alertInboxNeedsYou(ctx context.Context) {
	mode := inboxcontext.ParseNeedsYouAlertMode(os.Getenv(inboxNeedsYouAlertEnv))
	if mode == inboxcontext.NeedsYouAlertModeOff || !s.inbox.loaded.Load() {
		return
	}
	inboxNeedsYouAlertPasses.Add(1)
	go func() {
		defer inboxNeedsYouAlertPasses.Done()
		s.decideInboxNeedsYouAlerts(context.WithoutCancel(ctx), mode)
	}()
}

// needsYouAlertOf is what an alert decision is made for: the item's newest message.
func needsYouAlertOf(it *InboxItem) string {
	if it.Last == "" {
		return "-"
	}
	return it.Last
}

// needsYouAlertDue: the item is in "Needs you" for content that was sorted or worked on, and no decision was made
// for the messages it holds. An item still waiting for its first triage is not due yet. Under b.mu.
func needsYouAlertDue(it *InboxItem) bool {
	if it.status() != StatusAction || !(it.tiered() || it.Suggestion != nil || it.Handling != nil) {
		return false
	}
	return it.NeedsYouAlert == nil || it.NeedsYouAlert.Of != needsYouAlertOf(it)
}

// needsYouAlertIDs are the ids the owner's do-not-alert list is matched against: the sender's and the chat's.
func needsYouAlertIDs(it *InboxItem) []string {
	var ids []string
	if it.Lark != nil {
		ids = append(ids, it.Lark.SenderID, it.Lark.FeedID)
	}
	if it.Group != nil {
		ids = append(ids, it.Group.Thread)
	}
	if it.Connector != nil {
		ids = append(ids, it.Connector.Thread)
		for _, tag := range it.Connector.Tags {
			if tag.Key == connectorwire.TagSender || tag.Key == connectorwire.TagChat {
				ids = append(ids, tag.Value)
			}
		}
	}
	return ids
}

// needsYouAlertHandledSince says whether the owner dealt with the item since it last alerted them: a pass saw it
// read or filed (noteNeedsYouAlertHandled), or the chain holds a step of the owner's from then on: a reply (here or
// in the source), a decision on a suggestion, the item filed or reopened. Under b.mu.
func needsYouAlertHandledSince(it *InboxItem, a *inboxNeedsYouAlert) bool {
	if a.Handled || it.Read || !it.open() {
		return true
	}
	for i := len(it.Chain) - 1; i >= 0; i-- {
		e := &it.Chain[i]
		if e.At.Before(a.AlertedAt) {
			break
		}
		switch e.Kind {
		case ChainSent, ChainSelfReplied, ChainConfirmed, ChainRejected, ChainInstructed, ChainDone, ChainReopened:
			return true
		}
	}
	return false
}

// noteNeedsYouAlertHandled keeps what a pass sees of the owner dealing with an alerted item: read elsewhere or
// filed. Either can be undone by the next message before that message is decided, so it is noted when seen. The
// note is saved with the item's next save; the chain is the evidence that survives without one. Under b.mu.
func noteNeedsYouAlertHandled(it *InboxItem) {
	if a := it.NeedsYouAlert; a != nil && !a.Handled && !a.AlertedAt.IsZero() && (it.Read || !it.open()) {
		a.Handled = true
	}
}

// decideNeedsYouAlert is the decision for it as it is now: whether the owner is alerted, and the reason. born is
// when this process started: an item that entered "Needs you" before it is old. Under b.mu.
func (b *inboxBook) decideNeedsYouAlert(it *InboxItem, owner string, quiet map[string]bool, born, now time.Time) (alert bool, reason string) {
	alert, reason = inboxcontext.NeedsYouAlertScope(it.Source, it.Kind, it.Lark, it.Mail != nil, it.Doc != nil || it.Moment != nil)
	if !alert {
		return false, reason
	}
	entered := it.ArrivedAt
	if entered.IsZero() {
		entered = it.UpdatedAt
	}
	if it.Suggestion != nil && it.Suggestion.At.After(entered) {
		entered = it.Suggestion.At
	}
	recent := false
	if a := it.NeedsYouAlert; a != nil {
		recent = inboxcontext.NeedsYouAlertIsRecent(now, a.AlertedAt, needsYouAlertHandledSince(it, a))
	}
	block := inboxcontext.NeedsYouAlertBlock(
		it.VisibilityExcluded,
		isSelfAuthoredInboxItem(it, owner, nil),
		inboxcontext.NeedsYouAlertOnQuietList(quiet, needsYouAlertIDs(it)...),
		entered.Before(born),
		it.Read,
		b.mutedBy(it) != nil,
		it.Agent != nil && it.Agent.AutoAgentNotify != nil,
		recent,
	)
	if block != "" {
		return false, block
	}
	return true, reason
}

// noteNeedsYouAlert records one decision on the chain. A decision that repeats the entry before it (another batch of
// a group that still does not mention the owner) moves that entry's time instead of adding one. Under b.mu.
func (b *inboxBook) noteNeedsYouAlert(it *InboxItem, at time.Time, outcome, reason, hubSaid, notificationID string) {
	text, detail := inboxcontext.NeedsYouAlertChainCopy(b.userLang(), outcome, reason, hubSaid, notificationID)
	if n := len(it.Chain); n > 0 && it.Chain[n-1].Kind == ChainAlert && it.Chain[n-1].Text == text && it.Chain[n-1].Detail == detail {
		b.listMemo.forget(it.ID)
		it.Chain[n-1].At = at.UTC()
		return
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainAlert, At: at.UTC(), Text: text, Detail: detail, Via: ViaAssistant})
}

// decideInboxNeedsYouAlerts is one pass: every due item gets its decision, its marker and its chain entry, and what
// changed is saved. In record mode an item in scope is written down as one that would have been alerted.
func (s *Service) decideInboxNeedsYouAlerts(ctx context.Context, mode string) {
	b := &s.inbox
	b.mu.Lock()
	due := false
	for _, it := range b.items {
		noteNeedsYouAlertHandled(it)
		due = due || needsYouAlertDue(it)
	}
	b.mu.Unlock()
	if !due {
		return
	}
	owner := s.hello(ctx).Owner // not under b.mu
	quiet := inboxcontext.ParseNeedsYouAlertQuietList(os.Getenv(inboxNeedsYouAlertQuietEnv))
	now := time.Now().UTC()
	var decided []*InboxItem
	b.mu.Lock()
	cutoff := now.Add(-inboxKeepDone)
	hidden := b.larkDuplicates(cutoff, b.listedDoneCut(cutoff, true), true).hidden
	for _, it := range b.items {
		if !needsYouAlertDue(it) || hidden[it.ID] { // a hidden duplicate is not a row of its own: its survivor is decided
			continue
		}
		alert, reason := b.decideNeedsYouAlert(it, owner, quiet, s.born, now)
		prev := it.NeedsYouAlert
		mark := &inboxNeedsYouAlert{Of: needsYouAlertOf(it), Reason: reason, Outcome: inboxcontext.NeedsYouAlertSkipped, At: now}
		switch {
		case alert:
			mark.Outcome, mark.AlertedAt = inboxcontext.NeedsYouAlertRecorded, now
		case prev != nil && !prev.AlertedAt.IsZero():
			// A quiet decision keeps the last alert: the quiet time runs from it, not from each new message.
			mark.AlertedAt, mark.Handled = prev.AlertedAt, needsYouAlertHandledSince(it, prev)
		}
		it.NeedsYouAlert = mark
		b.noteNeedsYouAlert(it, now, mark.Outcome, reason, "", "")
		decided = append(decided, it)
	}
	b.mu.Unlock()
	if len(decided) > 0 {
		s.saveInbox(ctx, decided)
	}
}
