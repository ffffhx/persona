package inboxcontext

import (
	"cmp"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The needs-you alert pass (rules and copy: needs_you_alert.go). After every inbox change the items that entered
// "Needs you" are decided once for the messages they hold: the decision and its reason go into the item's marker,
// so the same item and messages are never decided twice, across restarts too, and the marker keeps the decisions
// made for the item, which the item's listing shows among its handling chain's entries (NeedsYouAlertChain,
// needs_you_alert_log.go). So is an open item outside "Needs you" whose processing conversation takes its new
// messages, for a new direct message or mention of the owner: triage never sorts that message, so the item's
// section would not move for it (NeedsYouAlertForConversation).
//
// The inbox owns the items, their lock and the push; it hands them to the pass through a host
// (NeedsYouAlertHost) and reads the mode from the assistant's environment, off unless set, so that a rollout can
// record for a while before it alerts anybody: NeedsYouAlertEnv is "record" (decide and keep the decision, alert
// nobody) or "on" (also push, through the assistant's one push entry, and write the push to the notifications log).
// NeedsYouAlertQuietEnv is the owner's do-not-alert list: the ids of the senders and chats that never alert
// (external contacts, bots a connector hands over as direct chats; ParseNeedsYouAlertQuietList). They are recorded
// and stay quiet.
//
// The push's level is the inbox's to name, and it names P0 outside the owner's quiet hours: with push grading on,
// the hub holds a P1 for the briefing and silences a P2, so only P0 rings; with it off, the decision gate lets the
// alert through at any level. Inside the quiet hours no level is named, and the existing rules cap the push as they
// cap every other one that is not P0. The devices' own quiet hours and the owner's attention mode apply in the hub
// as they always do.
const (
	NeedsYouAlertEnv      = "PERSONA_INBOX_NEEDS_YOU_ALERT"
	NeedsYouAlertQuietEnv = "PERSONA_INBOX_NEEDS_YOU_ALERT_QUIET"
)

// NeedsYouAlertChain is the kind of the entry a needs-you alert decision is listed as among an item's chain
// entries: alerted, held, failed, or not alerted and why. Drawn from its text with a generic icon by apps that do
// not know the kind.
const NeedsYouAlertChain = "alert"

// needsYouAlertMark is the stored form of an item's alert marker: the decision made for the messages up to Of.
// AlertedAt is when the item last alerted the owner (carried over from the marker before while that alert keeps it
// quiet), Handled that the owner was seen to deal with the item since (read it, or filed it). Log is the decisions
// made for the item, oldest first, and LogSeq numbers them: each marker takes them over from the one before
// (needs_you_alert_log.go).
type needsYouAlertMark struct {
	Of             string                  `json:"of"`
	Reason         string                  `json:"reason"`  // a NeedsYouAlert… reason
	Outcome        string                  `json:"outcome"` // skipped, recorded, pending, sent, held or failed
	NotificationID string                  `json:"notification_id,omitempty"`
	At             time.Time               `json:"at"`
	AlertedAt      time.Time               `json:"alerted_at,omitzero"`
	Handled        bool                    `json:"handled,omitempty"`
	Log            []needsYouAlertDecision `json:"log,omitempty"`
	LogSeq         int                     `json:"log_seq,omitempty"`
}

// NeedsYouAlertMark is an item's alert marker. The inbox keeps it with the item and never lists it. It wraps the
// stored form without exporting struct fields, as cardburst.EscalatedSnapshot does: what is stored is that form's
// JSON, key for key, and only a pass changes it.
type NeedsYouAlertMark struct{ state needsYouAlertMark }

// MarshalJSON implements json.Marshaler for NeedsYouAlertMark.
func (m NeedsYouAlertMark) MarshalJSON() ([]byte, error) { return json.Marshal(m.state) }

// UnmarshalJSON implements json.Unmarshaler for NeedsYouAlertMark.
func (m *NeedsYouAlertMark) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &m.state) }

// Of is the newest message the decision was made for.
func (m NeedsYouAlertMark) Of() string { return m.state.Of }

// Reason is why the decision went as it did, a NeedsYouAlert… reason.
func (m NeedsYouAlertMark) Reason() string { return m.state.Reason }

// Outcome is what became of the decision: skipped, recorded, pending, sent, held or failed.
func (m NeedsYouAlertMark) Outcome() string { return m.state.Outcome }

// NotificationID is the id of the alert's push and its record in the notifications log, "" without one.
func (m NeedsYouAlertMark) NotificationID() string { return m.state.NotificationID }

// At is when the decision was made.
func (m NeedsYouAlertMark) At() time.Time { return m.state.At }

// AlertedAt is when the item last alerted the owner, zero when it has not.
func (m NeedsYouAlertMark) AlertedAt() time.Time { return m.state.AlertedAt }

// NeedsYouAlertItem is what a pass reads of one inbox item, as the item is under the inbox's lock. Its fields are
// private (the domain rules' app-exported-record): NeedsYouAlertOf starts one, Blocks hands over the item's source
// blocks as they are, and every other step adds the one value its name says, so no two values of a kind sit side
// by side in a call.
type NeedsYouAlertItem struct {
	id, last, source, kind string
	lark                   *assistantwire.InboxLark
	group                  *assistantwire.InboxGroup
	connector              *assistantwire.InboxConnector
	mail, otherBlock       bool // a mail block; a document or feed block
	// inNeedsYou: the item is in "Needs you" for content that was sorted or worked on (an item still waiting for its
	// first triage is not). open and conversationTakes: it is open, and a processing conversation takes its new
	// messages instead of triage.
	inNeedsYou, open, conversationTakes bool
	read, excluded, autoAgent           bool // read elsewhere; outside the source's visibility boundary; an auto-started Agent's result alert covers it
	ownerResponse                       *connectorwire.OwnerResponse
	senderExternal                      *bool
	arrivedAt, updatedAt                time.Time
	title, sender, preview, summary     string
	// mark is where the item keeps its marker: nil in it while no decision was made.
	mark **NeedsYouAlertMark
}

// NeedsYouAlertOf is the item id, with where it keeps its marker (nil in it while no decision was made).
func NeedsYouAlertOf(id string, mark **NeedsYouAlertMark) NeedsYouAlertItem {
	return NeedsYouAlertItem{id: id, mark: mark}
}

// Blocks adds the item's Lark, group and connector blocks, nil without one.
func (v NeedsYouAlertItem) Blocks(lark *assistantwire.InboxLark, group *assistantwire.InboxGroup, connector *assistantwire.InboxConnector) NeedsYouAlertItem {
	v.lark, v.group, v.connector = lark, group, connector
	return v
}

// Newest adds the position of the item's newest message.
func (v NeedsYouAlertItem) Newest(last string) NeedsYouAlertItem { v.last = last; return v }

// From adds the item's source.
func (v NeedsYouAlertItem) From(source string) NeedsYouAlertItem { v.source = source; return v }

// OfKind adds the item's kind.
func (v NeedsYouAlertItem) OfKind(kind string) NeedsYouAlertItem { v.kind = kind; return v }

// HasMail says whether the item has a mail block.
func (v NeedsYouAlertItem) HasMail(mail bool) NeedsYouAlertItem { v.mail = mail; return v }

// HasOtherBlock says whether the item has a document or feed block.
func (v NeedsYouAlertItem) HasOtherBlock(other bool) NeedsYouAlertItem {
	v.otherBlock = other
	return v
}

// InNeedsYou says whether the item is in "Needs you" for content that was sorted or worked on.
func (v NeedsYouAlertItem) InNeedsYou(in bool) NeedsYouAlertItem { v.inNeedsYou = in; return v }

// Open says whether the item is open.
func (v NeedsYouAlertItem) Open(open bool) NeedsYouAlertItem { v.open = open; return v }

// ConversationTakes says whether a processing conversation takes the item's new messages instead of triage.
func (v NeedsYouAlertItem) ConversationTakes(takes bool) NeedsYouAlertItem {
	v.conversationTakes = takes
	return v
}

// Read says whether the item was read elsewhere.
func (v NeedsYouAlertItem) Read(read bool) NeedsYouAlertItem { v.read = read; return v }

// Excluded says whether the item is outside its source's visibility boundary.
func (v NeedsYouAlertItem) Excluded(excluded bool) NeedsYouAlertItem { v.excluded = excluded; return v }

// AutoAgent says whether an auto-started Agent's result alert covers the item.
func (v NeedsYouAlertItem) AutoAgent(covers bool) NeedsYouAlertItem { v.autoAgent = covers; return v }

// Answered adds the owner's response the connector reported, nil without one.
func (v NeedsYouAlertItem) Answered(response *connectorwire.OwnerResponse) NeedsYouAlertItem {
	v.ownerResponse = response
	return v
}

// SenderExternal adds the connector's word on the newest message's sender: nil when it is not known.
func (v NeedsYouAlertItem) SenderExternal(external *bool) NeedsYouAlertItem {
	v.senderExternal = external
	return v
}

// Arrived adds when the item's newest content arrived. It is the time the alert's period is held against: a reply
// suggestion drafted later does not make a message that arrived before the period began a new one.
func (v NeedsYouAlertItem) Arrived(at time.Time) NeedsYouAlertItem { v.arrivedAt = at; return v }

// Updated adds when the item was last updated.
func (v NeedsYouAlertItem) Updated(at time.Time) NeedsYouAlertItem { v.updatedAt = at; return v }

// Titled adds the item's title.
func (v NeedsYouAlertItem) Titled(title string) NeedsYouAlertItem { v.title = title; return v }

// SentBy adds the newest message's sender as the source names it.
func (v NeedsYouAlertItem) SentBy(sender string) NeedsYouAlertItem { v.sender = sender; return v }

// Previewed adds the item's preview.
func (v NeedsYouAlertItem) Previewed(preview string) NeedsYouAlertItem { v.preview = preview; return v }

// Summarized adds the item's summary.
func (v NeedsYouAlertItem) Summarized(summary string) NeedsYouAlertItem {
	v.summary = summary
	return v
}

// NeedsYouAlertHost is the inbox as a pass uses it. T is the inbox's item. Its fields are private (the domain rules'
// app-exported-record) and it is built in groups that follow the lock: NeedsYouAlertInbox, Reads, Judges, Hides and
// Notes take what a pass calls with the lock held, Outside and Hub what it calls without it. The clock is the one
// that is called both ways: without the lock for the time of a pass's decisions, and with it held when an alert's
// push has been answered and its outcome is written down.
type NeedsYouAlertHost[T comparable] struct {
	lock       sync.Locker
	now        func() time.Time
	lang       func() i18n.Lang
	sourceName func(source string) string
	items      func() map[string]T
	view       func(T) NeedsYouAlertItem
	owner      func() string
	own        func(it T, owner string) bool
	muted      func(T) bool
	ownerActed func(it T, since time.Time) bool
	hidden     func(now time.Time) map[string]bool
	note       func(it T)
	hub        bool
	claim      func(notificationID string) bool
	push       func(itemID string, n assistantwire.Notification) (outcome, hubSaid string)
	save       func([]T)
}

// NeedsYouAlertInbox is the inbox's items behind their lock: items is the inbox's map and view what a pass reads of
// one item, both called with lock held.
func NeedsYouAlertInbox[T comparable](lock sync.Locker, items func() map[string]T, view func(T) NeedsYouAlertItem) NeedsYouAlertHost[T] {
	return NeedsYouAlertHost[T]{lock: lock, items: items, view: view}
}

// Reads adds the clock, the owner's language and a source's name as the owner sees it. The language and the name
// are asked for with the lock held. The clock is asked for both without the lock (the time of a pass's decisions)
// and with it held (the time an alert's outcome is written down), so it must not take the lock itself.
func (h NeedsYouAlertHost[T]) Reads(now func() time.Time, lang func() i18n.Lang, sourceName func(source string) string) NeedsYouAlertHost[T] {
	h.now, h.lang, h.sourceName = now, lang, sourceName
	return h
}

// Judges adds what a decision asks of an item: own whether its newest content is the owner's or Persona's own, muted
// whether a mute covers it, ownerActed whether its chain holds a step of the owner's from since on (a reply, here or
// in the source, a decision on a suggestion, the item filed or reopened). With the lock held.
func (h NeedsYouAlertHost[T]) Judges(own func(it T, owner string) bool, muted func(T) bool, ownerActed func(it T, since time.Time) bool) NeedsYouAlertHost[T] {
	h.own, h.muted, h.ownerActed = own, muted, ownerActed
	return h
}

// Hides adds the ids of the duplicates the list hides at now: not rows of their own, their survivor is decided.
// With the lock held.
func (h NeedsYouAlertHost[T]) Hides(hidden func(now time.Time) map[string]bool) NeedsYouAlertHost[T] {
	h.hidden = hidden
	return h
}

// Notes adds what the inbox does when a decision was written into an item's marker: the item is listed with one
// entry more, so what the inbox remembers of its listing no longer holds. With the lock held.
func (h NeedsYouAlertHost[T]) Notes(note func(it T)) NeedsYouAlertHost[T] {
	h.note = note
	return h
}

// Outside adds the owner's name and what saves the items a pass changed. Both are called without the lock.
func (h NeedsYouAlertHost[T]) Outside(owner func() string, save func([]T)) NeedsYouAlertHost[T] {
	h.owner, h.save = owner, save
	return h
}

// Hub adds the push: has says the assistant has a hub to ask, claim takes a notification id in the notifications
// log (false when the log already holds it), and push asks the hub for the push and writes it to the log whatever
// became of it, answering with the outcome and what the hub said (NeedsYouAlertPushOutcome). claim and push are
// called without the lock.
func (h NeedsYouAlertHost[T]) Hub(has bool, claim func(notificationID string) bool, push func(itemID string, n assistantwire.Notification) (outcome, hubSaid string)) NeedsYouAlertHost[T] {
	h.hub, h.claim, h.push = has, claim, push
	return h
}

// of is what an alert decision is made for: the item's newest message.
func (v NeedsYouAlertItem) of() string {
	if v.last == "" {
		return "-"
	}
	return v.last
}

// scope is the scope's answer for the item as it is now (NeedsYouAlertScope).
func (v NeedsYouAlertItem) scope() (alert bool, reason string) {
	return NeedsYouAlertScope(v.source, v.kind, v.lark, v.mail, v.otherBlock)
}

// due: no decision was made for the messages the item holds, and either it is in "Needs you" or a processing
// conversation takes its new direct message or mention. Whatever tier the item had, such a message is decided once:
// a colleague's mention that joins an item the conversation already concluded as FYI, or one it is still working
// on, would otherwise never ring.
func (v NeedsYouAlertItem) due() bool {
	if !v.inNeedsYou {
		if inScope, _ := v.scope(); !NeedsYouAlertForConversation(v.open, v.conversationTakes, inScope) {
			return false
		}
	}
	return *v.mark == nil || (*v.mark).state.Of != v.of()
}

// quietIDs are the ids the owner's do-not-alert list is matched against: the sender's and the chat's. The sender is
// the newest message's. In a group mention that is the last speaker, who need not be the one who mentioned the
// owner: a listed contact who answers a colleague's mention keeps the item quiet, and a listed contact's mention
// that somebody else answered is not kept quiet by the sender's id (the chat's id is the one that always holds).
// The list is the owner's own and is matched as it was; telling the two apart needs the mentioner's id from the
// connector.
func (v NeedsYouAlertItem) quietIDs() []string {
	var ids []string
	if v.lark != nil {
		ids = append(ids, v.lark.SenderID, v.lark.FeedID)
	}
	if v.group != nil {
		ids = append(ids, v.group.Thread)
	}
	if v.connector != nil {
		ids = append(ids, v.connector.Thread)
		for _, tag := range v.connector.Tags {
			if tag.Key == connectorwire.TagSender || tag.Key == connectorwire.TagChat {
				ids = append(ids, tag.Value)
			}
		}
	}
	return ids
}

// noteHandled keeps what a pass sees of the owner dealing with an alerted item: read elsewhere or filed. Either can
// be undone by the next message before that message is decided, so it is noted when seen. The note is saved with
// the item's next save; the chain is the evidence that survives without one.
func (v NeedsYouAlertItem) noteHandled() {
	if a := *v.mark; a != nil && !a.state.Handled && !a.state.AlertedAt.IsZero() && (v.read || !v.open) {
		a.state.Handled = true
	}
}

// ChainStepSince says whether the chain holds an entry of one of kinds from since on. It walks back from the newest
// entry and stops at the first one before since.
func ChainStepSince[E any](chain []E, since time.Time, stepOf func(E) ChainStep, kinds ...string) bool {
	for i := len(chain) - 1; i >= 0; i-- {
		e := stepOf(chain[i])
		if e.at.Before(since) {
			break
		}
		for _, kind := range kinds {
			if e.kind == kind {
				return true
			}
		}
	}
	return false
}

// needsYouAlertHandledSince says whether the owner dealt with the item since it last alerted them: a pass saw it
// read or filed (noteHandled), or the chain holds a step of the owner's from then on.
func needsYouAlertHandledSince[T comparable](h NeedsYouAlertHost[T], it T, v NeedsYouAlertItem, a *NeedsYouAlertMark) bool {
	return a.state.Handled || v.read || !v.open || h.ownerActed(it, a.state.AlertedAt)
}

// decideNeedsYouAlert is the decision for the item as it is now: whether the owner is alerted, and the reason. born
// is when the alert's period began: an item that entered "Needs you" before it is old.
func decideNeedsYouAlert[T comparable](h NeedsYouAlertHost[T], it T, v NeedsYouAlertItem, owner string, quiet map[string]bool, born, now time.Time) (alert bool, reason string) {
	alert, reason = v.scope()
	if !alert {
		return false, reason
	}
	entered := v.arrivedAt
	if entered.IsZero() {
		entered = v.updatedAt
	}
	recent := false
	if a := *v.mark; a != nil {
		recent = NeedsYouAlertIsRecent(now, a.state.AlertedAt, needsYouAlertHandledSince(h, it, v, a))
	}
	block := NeedsYouAlertBlock(
		v.excluded,
		h.own(it, owner),
		NeedsYouAlertOwnerReplied(v.ownerResponse),            // the reply was reported before this decision was made
		NeedsYouAlertSenderExternal(reason, v.senderExternal), // a direct chat only: a group's last speaker is not who mentioned the owner
		NeedsYouAlertOnQuietList(quiet, v.quietIDs()...),
		entered.Before(born),
		v.read,
		h.muted(it),
		v.autoAgent,
		recent,
	)
	if block != "" {
		return false, block
	}
	return true, reason
}

// needsYouAlertSend is an alert a pass claimed: the item, its marker and the push to ask the hub for.
type needsYouAlertSend[T comparable] struct {
	item T
	id   string
	slot **NeedsYouAlertMark
	mark *NeedsYouAlertMark
	n    assistantwire.Notification
}

// RunNeedsYouAlerts is one pass: every due item gets its decision and its marker, the decision joins the ones the
// marker keeps, and what changed is saved. In record mode an item in scope is written down as one that would have
// been alerted; when the alert is on, its push is asked for after the pass let go of the lock, and the decision
// kept says what the hub did. Passes that overlap decide each item once: the marker is set under the lock. quiet is
// the owner's do-not-alert list. since is when the alert's period began (NeedsYouAlertPeriod.Since): an item that
// entered "Needs you" before it is old. It is asked once, without the lock, by a pass that has something to decide.
func RunNeedsYouAlerts[T comparable](mode string, quiet map[string]bool, since func() time.Time, h NeedsYouAlertHost[T]) {
	h.lock.Lock()
	due := false
	for _, it := range h.items() {
		v := h.view(it)
		v.noteHandled()
		due = due || v.due()
	}
	h.lock.Unlock()
	if !due {
		return
	}
	owner := h.owner() // not under the lock
	born := since()    // not under the lock: the first pass reads the period the assistant keeps
	now := h.now().UTC()
	var decided []T
	var sends []needsYouAlertSend[T]
	h.lock.Lock()
	hidden := h.hidden(now)
	for _, it := range h.items() {
		v := h.view(it)
		if !v.due() || hidden[v.id] {
			continue
		}
		alert, reason := decideNeedsYouAlert(h, it, v, owner, quiet, born, now)
		prev := *v.mark
		mark := &NeedsYouAlertMark{state: needsYouAlertMark{Of: v.of(), Reason: reason, Outcome: NeedsYouAlertSkipped, At: now}}
		if prev != nil {
			mark.state.Log, mark.state.LogSeq = prev.state.Log, prev.state.LogSeq
		}
		*v.mark = mark
		switch {
		case alert && mode == NeedsYouAlertModeOn:
			// Claimed here, under the lock, so no other pass alerts for these messages; settled when the hub answered.
			mark.state.Outcome, mark.state.AlertedAt = NeedsYouAlertPending, now
			mark.state.NotificationID = NeedsYouAlertID(v.id, mark.state.Of)
			sends = append(sends, needsYouAlertSend[T]{item: it, id: v.id, slot: v.mark, mark: mark,
				n: NeedsYouAlertNotification(h.lang(), v.id, v.title, v.sender, v.preview, v.summary, h.sourceName(v.source), mark.state.NotificationID)})
			continue
		case alert:
			mark.state.Outcome, mark.state.AlertedAt = NeedsYouAlertRecorded, now
		case prev != nil && !prev.state.AlertedAt.IsZero():
			// A quiet decision keeps the last alert: the quiet time runs from it, not from each new message.
			mark.state.AlertedAt, mark.state.Handled = prev.state.AlertedAt, needsYouAlertHandledSince(h, it, v, prev)
		}
		noteNeedsYouAlert(h, it, mark, mark.state.Of, now, mark.state.Outcome, reason, "", "")
		decided = append(decided, it)
	}
	h.lock.Unlock()
	for _, send := range sends {
		outcome, duplicate, hubSaid := askNeedsYouAlertPush(h, send.id, send.n)
		h.lock.Lock()
		send.mark.state.Outcome = outcome
		if duplicate { // the only outcome that changes why: sent, held and failed keep the decision's reason
			send.mark.state.Reason = NeedsYouAlertDuplicate
		}
		cur := *send.slot // the item's marker now: this alert's own, or a newer message's that took its decisions over
		if outcome != NeedsYouAlertSent {
			// Nothing rang: the next message is not kept quiet by an alert that never reached the owner, whether
			// this marker still stands or a newer one already took the claim's time over.
			if cur != nil && cur.state.AlertedAt.Equal(send.mark.state.AlertedAt) {
				cur.state.AlertedAt = time.Time{}
			}
			send.mark.state.AlertedAt = time.Time{}
		}
		if h.items()[send.id] == send.item && cur != nil {
			noteNeedsYouAlert(h, send.item, cur, send.mark.state.Of, h.now().UTC(), outcome, send.mark.state.Reason, hubSaid, send.n.ID)
			decided = append(decided, send.item)
		}
		h.lock.Unlock()
	}
	if len(decided) > 0 {
		h.save(decided)
	}
}

// noteNeedsYouAlert keeps one decision, made for the messages up to of, with the decisions before it in mark, the
// item's marker now, worded in the owner's language, and tells the inbox that the item's listing changed. Each
// decision is kept on its own: what it was made for, when, what became of it and why.
func noteNeedsYouAlert[T comparable](h NeedsYouAlertHost[T], it T, mark *NeedsYouAlertMark, of string, at time.Time, outcome, reason, hubSaid, notificationID string) {
	text, detail := NeedsYouAlertChainCopy(h.lang(), outcome, reason, hubSaid, notificationID)
	mark.logDecision(needsYouAlertDecision{Of: of, At: at, Outcome: outcome, Reason: reason, NotificationID: notificationID, Text: text, Detail: detail})
	h.note(it)
}

// askNeedsYouAlertPush asks for one alert's push and says what became of it: sent, held (with the hub's reason: push
// grading, an attention mode, a mute, no device), failed, or skipped as a duplicate when the log already holds this
// alert (duplicate: the one outcome that replaces the decision's reason).
func askNeedsYouAlertPush[T comparable](h NeedsYouAlertHost[T], itemID string, n assistantwire.Notification) (outcome string, duplicate bool, hubSaid string) {
	if !h.hub {
		return NeedsYouAlertFailed, false, "no_hub"
	}
	if !h.claim(n.ID) {
		return NeedsYouAlertSkipped, true, ""
	}
	outcome, hubSaid = h.push(itemID, n)
	return outcome, false, hubSaid
}

// NeedsYouAlertPushOutcome says what became of a push the hub was asked for: err is the request's failure, missed
// why it reached no device ("" when it did), hubReason the hub's own word on a push it kept back.
func NeedsYouAlertPushOutcome(err error, missed, hubReason string) (outcome, hubSaid string) {
	switch {
	case err != nil:
		return NeedsYouAlertFailed, "request_failed"
	case missed != "":
		return NeedsYouAlertHeld, cmp.Or(hubReason, missed)
	}
	return NeedsYouAlertSent, ""
}

// NeedsYouAlertRecord is the notifications log's record of an alert's push n, whatever became of it (outcome, as
// NeedsYouAlertPushOutcome says it): a failed request is written down with its error, a push kept back with the hub's
// own word on it (held, hubReason). The record carries the item's id and the item's chain entry carries the
// record's, so each is found from the other. source names the alert in the log.
func NeedsYouAlertRecord(n assistantwire.Notification, itemID, source, outcome string, err error, held bool, hubReason string) assistantwire.NotificationRecord {
	rec := assistantwire.NotificationRecord{ID: assistantwire.NotificationID(n.ID), Kind: assistantwire.NotificationKindNotifyUser, Source: source,
		Title: n.Title, Body: n.Body, PushLevel: n.Level, InboxItemID: assistantwire.ExternalInboxItemID(itemID)}
	switch outcome {
	case NeedsYouAlertFailed:
		rec.DeliveryFailed, rec.DeliveryReason = true, err.Error()
	case NeedsYouAlertHeld:
		rec.Held, rec.HeldReason = held, hubReason
	}
	return rec
}

// NeedsYouAlertNotification is the push for an item: the chat's name, who wrote and the newest message's preview. It
// is the owner's to decide (the decision gate lets it through when push grading is off), keyed by its own id so the
// hub's same-subject rules never fold two batches of messages into one, and it opens the item where the hub and the
// app take the path (assistantwire.PushLinkOK). Its level is chosen when it is sent.
func NeedsYouAlertNotification(l i18n.Lang, itemID, itemTitle, itemSender, preview, summary, sourceName, id string) assistantwire.Notification {
	title := textfmt.Clip(textfmt.OneLine(itemTitle), 60)
	sender := textfmt.Clip(textfmt.OneLine(itemSender), 40)
	if title == "" {
		title, sender = sender, ""
	}
	body := textfmt.Clip(textfmt.OneLine(preview), 140)
	if body == "" {
		body = textfmt.Clip(textfmt.OneLine(summary), 140)
	}
	if sender != "" && sender != title && body != "" {
		body = sender + ": " + body
	}
	n := assistantwire.Notification{ID: id, Title: i18n.T(l, "assistant-inbox_chain.alert_push_title", i18n.Args{"title": i18n.Verbatim(title)}),
		Body: body, Subtitle: sourceName, RelatedKey: id, GateClass: assistantwire.PushGateDecision}
	if link := "/inbox/" + itemID; assistantwire.PushLinkOK(link) {
		n.Link = link
	}
	return n
}
