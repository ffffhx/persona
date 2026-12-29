package assistant

import (
	"cmp"
	"context"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Needs-you alerts (rules and copy: inboxcontext/needs_you_alert.go). After every inbox change the items that entered
// "Needs you" are decided once for the messages they hold: the decision and its reason go on the item's handling
// chain (ChainAlert) and into its marker, so the same item and messages are never decided twice, across restarts too.
// So is an open item outside "Needs you" whose processing conversation takes its new messages, for a new direct
// message or mention of the owner: triage never sorts that message, so the item's section would not move for it
// (needsYouAlertForConversation).
//
// The mode comes from the assistant's environment, off unless set, so that a rollout can record for a while before
// it alerts anybody: PERSONA_INBOX_NEEDS_YOU_ALERT is "record" (decide and write the chain, alert nobody) or "on"
// (also push, through the assistant's one push entry, and write the push to the notifications log).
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

// needsYouAlertDue: no decision was made for the messages the item holds, and either it is in "Needs you" for content
// that was sorted or worked on, or a processing conversation takes its new direct message or mention
// (needsYouAlertForConversation). An item still waiting for its first triage is not due yet. Under b.mu.
func needsYouAlertDue(it *InboxItem) bool {
	inNeedsYou := it.status() == StatusAction && (it.tiered() || it.Suggestion != nil || it.Handling != nil)
	if !inNeedsYou && !needsYouAlertForConversation(it) {
		return false
	}
	return it.NeedsYouAlert == nil || it.NeedsYouAlert.Of != needsYouAlertOf(it)
}

// needsYouAlertScope is the scope's answer for it as it is now (inboxcontext.NeedsYouAlertScope). Under b.mu.
func needsYouAlertScope(it *InboxItem) (alert bool, reason string) {
	return inboxcontext.NeedsYouAlertScope(it.Source, it.Kind, it.Lark, it.Mail != nil, it.Doc != nil || it.Moment != nil)
}

// needsYouAlertForConversation: an open item whose new messages go to its processing conversation instead of triage
// (handlesNewMessages; triageInbox stamps them sorted without asking), holding a direct message or a mention of the
// owner. Whatever tier the item had, such a message is decided once: a colleague's mention that joins an item the
// conversation already concluded as FYI, or one it is still working on, would otherwise never ring. Under b.mu.
func needsYouAlertForConversation(it *InboxItem) bool {
	inScope, _ := needsYouAlertScope(it)
	return inboxcontext.NeedsYouAlertForConversation(it.open(), it.handlesNewMessages(), inScope)
}

// needsYouAlertIDs are the ids the owner's do-not-alert list is matched against: the sender's and the chat's. The
// sender is the newest message's. In a group mention that is the last speaker, who need not be the one who mentioned
// the owner: a listed contact who answers a colleague's mention keeps the item quiet, and a listed contact's mention
// that somebody else answered is not kept quiet by the sender's id (the chat's id is the one that always holds).
// The list is the owner's own and is matched as it was; telling the two apart needs the mentioner's id from the
// connector.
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
	alert, reason = needsYouAlertScope(it)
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
		inboxcontext.NeedsYouAlertOwnerReplied(it.OwnerResponse),            // the reply was reported before this decision was made
		inboxcontext.NeedsYouAlertSenderExternal(reason, it.SenderExternal), // a direct chat only: a group's last speaker is not who mentioned the owner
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
// changed is saved. In record mode an item in scope is written down as one that would have been alerted; when the
// alert is on, its push is asked for after the pass let go of the book, and its chain entry says what the hub did.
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
	var sends []inboxNeedsYouSend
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
		it.NeedsYouAlert = mark
		switch {
		case alert && mode == inboxcontext.NeedsYouAlertModeOn:
			// Claimed here, under the lock, so no other pass alerts for these messages; settled when the hub answered.
			mark.Outcome, mark.AlertedAt = inboxcontext.NeedsYouAlertPending, now
			mark.NotificationID = inboxcontext.NeedsYouAlertID(it.ID, mark.Of)
			sends = append(sends, inboxNeedsYouSend{item: it, mark: mark, n: b.needsYouAlertNotification(it, mark.NotificationID)})
			continue
		case alert:
			mark.Outcome, mark.AlertedAt = inboxcontext.NeedsYouAlertRecorded, now
		case prev != nil && !prev.AlertedAt.IsZero():
			// A quiet decision keeps the last alert: the quiet time runs from it, not from each new message.
			mark.AlertedAt, mark.Handled = prev.AlertedAt, needsYouAlertHandledSince(it, prev)
		}
		b.noteNeedsYouAlert(it, now, mark.Outcome, reason, "", "")
		decided = append(decided, it)
	}
	b.mu.Unlock()
	for _, send := range sends {
		outcome, duplicate, hubSaid := s.sendInboxNeedsYouAlert(ctx, send.item.ID, send.n)
		b.mu.Lock()
		send.mark.Outcome = outcome
		if duplicate { // the only outcome that changes why: sent, held and failed keep the decision's reason
			send.mark.Reason = inboxcontext.NeedsYouAlertDuplicate
		}
		if outcome != inboxcontext.NeedsYouAlertSent {
			// Nothing rang: the next message is not kept quiet by an alert that never reached the owner, whether
			// this marker still stands or a newer one already took the claim's time over.
			if cur := send.item.NeedsYouAlert; cur != nil && cur.AlertedAt.Equal(send.mark.AlertedAt) {
				cur.AlertedAt = time.Time{}
			}
			send.mark.AlertedAt = time.Time{}
		}
		if b.items[send.item.ID] == send.item {
			b.noteNeedsYouAlert(send.item, time.Now(), outcome, send.mark.Reason, hubSaid, send.n.ID)
			decided = append(decided, send.item)
		}
		b.mu.Unlock()
	}
	if len(decided) > 0 {
		s.saveInbox(ctx, decided)
	}
}

// inboxNeedsYouSend is an alert a pass claimed: the item, its marker and the push to ask the hub for.
type inboxNeedsYouSend struct {
	item *InboxItem
	mark *inboxNeedsYouAlert
	n    Notification
}

// inboxNeedsYouAlertSource names the alert in the notifications log: its card source (card_layers.go).
const inboxNeedsYouAlertSource = cardInboxNeedsYou

// needsYouAlertNotification is the push for it: the chat's name, who wrote and the newest message's preview. It is
// the owner's to decide (the decision gate lets it through when push grading is off), keyed by its own id so the
// hub's same-subject rules never fold two batches of messages into one, and it opens the item where the hub and the
// app take the path (assistantwire.PushLinkOK). Its level is chosen when it is sent. Under b.mu.
func (b *inboxBook) needsYouAlertNotification(it *InboxItem, id string) Notification {
	title := clip(oneLine(it.Title), 60)
	sender := clip(oneLine(it.Sender), 40)
	if title == "" {
		title, sender = sender, ""
	}
	body := clip(oneLine(it.Preview), 140)
	if body == "" {
		body = clip(oneLine(it.Summary), 140)
	}
	if sender != "" && sender != title && body != "" {
		body = sender + ": " + body
	}
	n := Notification{ID: id, Title: i18n.T(b.userLang(), "assistant-inbox_chain.alert_push_title", i18n.Args{"title": i18n.Verbatim(title)}),
		Body: body, Subtitle: b.sourceName(it.Source), RelatedKey: id, GateClass: assistantwire.PushGateDecision}
	if link := "/inbox/" + it.ID; assistantwire.PushLinkOK(link) {
		n.Link = link
	}
	return n
}

// sendInboxNeedsYouAlert asks the hub for the push through the one entry every push of the assistant's takes
// (pushResult), writes it to the notifications log whatever became of it, and says what did: sent, held (with the
// hub's reason: push grading, an attention mode, a mute, no device), failed, or skipped as a duplicate when the log
// already holds this alert (duplicate: the one outcome that replaces the decision's reason).
//
// The level: P0. With push grading on, the hub holds a P1 for the briefing and silences a P2, so only P0 rings; with
// it off, the decision gate lets the alert through at any level. Inside the owner's quiet hours
// (assistant.todos_v2_quiet_hours) no level is named instead: the existing rules then cap the push as they cap every
// other one that is not P0 (applyTodosV2PushAttention), and the devices' own quiet hours and the owner's attention
// mode apply in the hub as they always do.
func (s *Service) sendInboxNeedsYouAlert(ctx context.Context, itemID string, n Notification) (outcome string, duplicate bool, hubSaid string) {
	if s.hub == nil {
		return inboxcontext.NeedsYouAlertFailed, false, "no_hub"
	}
	if !s.notifyLog().ClaimOnce(ctx, n.ID) {
		return inboxcontext.NeedsYouAlertSkipped, true, ""
	}
	if _, quiet := autopullInQuietHours(s.settings(ctx), time.Now()); !quiet {
		n.Level = assistantwire.LevelP0
	}
	res, err := s.pushResult(withCard(ctx, cardInboxNeedsYou), n) // the card ledger counts it as an alert the owner subscribed to
	// The record carries the item's id and the item's chain entry carries the record's: each is found from the other.
	entry := notificationEntry{id: n.ID, kind: assistantwire.NotificationKindNotifyUser, source: inboxNeedsYouAlertSource,
		title: n.Title, body: n.Body, pushLevel: n.Level, inboxItemID: itemID}
	switch missed := pushgrade.Missed(res); {
	case err != nil:
		outcome, hubSaid = inboxcontext.NeedsYouAlertFailed, "request_failed"
		entry.deliveryFailed, entry.deliveryReason = true, err.Error()
	case missed != "":
		outcome, hubSaid = inboxcontext.NeedsYouAlertHeld, cmp.Or(res.Reason, missed)
		entry.held, entry.heldReason = res.Held, res.Reason
	default:
		outcome = inboxcontext.NeedsYouAlertSent
	}
	s.recordNotification(ctx, entry)
	return outcome, false, hubSaid
}
