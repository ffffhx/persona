package inboxcontext

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// A group mention decided message by message (the item-level rule: needs_you_alert.go). The item-level rule decides
// an item once for its newest message, and a group item stays a mention while any unanswered message mentions the
// owner. So an ordinary message that follows a mention is decided as a mention again: once the quiet time is over,
// or at once when the push before reached no device, it rings for a mention that was already decided.
//
// This rule decides each mention once instead, by the mentioning message's id:
//   - Only a colleague's unanswered message that mentions the owner by name counts. One from an outside contact, a
//     bot, or a sender the connector did not confirm as a colleague is written down with its reason and stays quiet.
//   - A mention is decided once. A message that follows it without mentioning the owner, or the same mention read
//     again, finds nothing new and stays quiet (NeedsYouAlertMentionJudged), whatever became of the mention's push.
//   - A new mention is decided on its own. The quiet time (NeedsYouAlertCooldown) keeps it quiet only after an alert
//     that the hub is known to have handed to a device and that the owner has not dealt with; a mention kept quiet
//     that way is decided too and never rings later. While the alert before is still queued, or what became of it is
//     not known (nobody answered, or the hub named no devices), the new mention is not kept quiet by it. If the
//     earlier one then arrives, the owner may be alerted twice within a short time: that was chosen over losing the
//     new mention.
//   - A push that was asked for is never asked for again: a queued one is handed over by the outbox or the hub, and
//     one whose outcome is not known may have rung.
//   - A mention decided on an item stays decided on the item that follows it in the same chat
//     (carryNeedsYouMentions): the owner can deal with an item without answering in the source, and the connector
//     then lists the old mention as unanswered on the chat's next item.
//
// The rule has its own switch (NeedsYouAlertByMessageEnv), off by default, beside the item-level rule's. With
// "record" it decides beside the item-level rule and only keeps what it would have done; with "on" it decides the
// group mentions in the item-level rule's place, and that rule's mode still says whether a decision is only recorded
// or pushed. What was only recorded and what was pushed are kept apart (the verdicts below): a recorded alert never
// keeps a pushed one quiet.
//
// It needs to know which unanswered messages mention the owner and who wrote each: a connector reports them with
// its thing (connectorwire.InboxThing.Messages, kept with the item: needs_you_alert_reported.go). An item whose
// connector reported none stays quiet with NeedsYouAlertNoMessages, and a mention whose sender has no confirmed kind
// with NeedsYouAlertMentionerUnknown.

// NeedsYouAlertByMessageEnv names the mode of the message-by-message rule for group mentions, read like
// NeedsYouAlertEnv (ParseNeedsYouAlertMode): off unless set.
const NeedsYouAlertByMessageEnv = "PERSONA_INBOX_NEEDS_YOU_ALERT_BY_MESSAGE"

// Why the message-by-message rule keeps a group mention quiet, beside the item-level rule's reasons.
const (
	NeedsYouAlertNoMessages        = "no_messages"        // the connector did not say which messages mention the owner
	NeedsYouAlertNoOpenMention     = "no_open_mention"    // no unanswered message mentions the owner by name
	NeedsYouAlertMentionerExternal = "mentioner_external" // whoever mentioned the owner is outside their organization
	NeedsYouAlertMentionerBot      = "mentioner_bot"
	NeedsYouAlertMentionerUnknown  = "mentioner_unknown" // not confirmed as a colleague
	NeedsYouAlertMentionJudged     = "mention_judged"    // every colleague's mention was decided before
)

// NeedsYouAlertUnknown is the outcome of a decision whose push was asked for and whose fate is not known: the hub
// did not answer, or it had seen the push before and no longer knows what became of it.
const NeedsYouAlertUnknown = "unknown"

// What is known of where a push went (NeedsYouAlertPushDelivery). "Sent" is the hub's count of the device routes it
// handed the push to: it does not say that the owner saw it.
const (
	NeedsYouDeliverySent    = "sent"     // the hub handed it to at least one device
	NeedsYouDeliveryNotSent = "not_sent" // refused, or no device takes it: nothing rang and nothing will
	NeedsYouDeliveryQueued  = "queued"   // kept for the hub or for an offline device: it may still arrive
	NeedsYouDeliveryUnknown = "unknown"  // never answered, or answered without a word on the devices: it may have rung
	NeedsYouDeliveryHeld    = "held"     // push grading, an attention mode or the decision gate kept it back
)

// NeedsYouAlertPushDelivery says what is known of where a push went. err is the request's failure and refused says
// that the failure is a final answer (the manager or the hub refused it) and not a link that dropped or a wait that
// ran out; res is the hub's answer and outcome what NeedsYouAlertPushOutcome made of it. An answer that names no
// device count (a hub that does not report it, or a push it handed over before) says nothing of where the push went:
// that is not known, however the request went.
func NeedsYouAlertPushDelivery(err error, refused bool, res assistantwire.NotifyResult, outcome string) string {
	switch {
	case err != nil && refused:
		return NeedsYouDeliveryNotSent
	case err != nil:
		return NeedsYouDeliveryUnknown
	case res.Queued:
		return NeedsYouDeliveryQueued
	case res.Unknown, outcome == NeedsYouAlertSent && res.Devices == nil:
		return NeedsYouDeliveryUnknown
	case outcome == NeedsYouAlertSent:
		return NeedsYouDeliverySent
	case res.Held:
		return NeedsYouDeliveryHeld
	case res.Kept > 0 && res.Devices != nil && *res.Devices == 0:
		return NeedsYouDeliveryQueued
	}
	return NeedsYouDeliveryNotSent
}

// The kinds of sender a connector may confirm for a mentioning message; anything else is not confirmed.
const (
	needsYouSenderColleague = "colleague"
	needsYouSenderExternal  = "external"
	needsYouSenderBot       = "bot"
)

// needsYouMention is one unanswered message that mentions the owner by name (an at-all alone is not one): its id,
// its sender's id as the source has it and the kind of sender the connector confirmed.
type needsYouMention struct{ id, sender, class string }

// needsYouMentions is what a connector reported of an item's mentions: the unanswered messages that mention the
// owner by name, oldest first. An item holds none (nil) while its connector did not report them, which is not the
// same as a report that names no message.
type needsYouMentions struct{ list []needsYouMention }

// NeedsYouMentionsMax is how many decided mentions an item keeps: the newest ones.
const NeedsYouMentionsMax = 50

// needsYouMentionJudged is the stored form of one decided mention: the message's id, when it was decided and its
// verdict. A verdict is NeedsYouAlertRecorded (it would have alerted: record only), NeedsYouAlertPending (its push
// is on its way), what became of the push (a NeedsYouDelivery… word, or NeedsYouAlertDuplicate), the reason the
// mention was kept quiet (NeedsYouAlertBlock), or needsYouMentionCarried, which has no time.
type needsYouMentionJudged struct {
	ID      string    `json:"id"`
	Verdict string    `json:"verdict"`
	At      time.Time `json:"at,omitzero"`
}

// needsYouMentionCarried is the verdict of a mention that was decided on another item of the same chat
// (carryNeedsYouMentions): it is known as decided and nothing else is known of it here.
const needsYouMentionCarried = "carried"

// mentionScope is where the ids of the item's messages are unique: its source, the account that read it and its
// chat. "" when the source or the chat is not known: nothing can be said of such an item's messages elsewhere.
func (v NeedsYouAlertItem) mentionScope() string {
	chat := ""
	switch {
	case v.connector != nil:
		chat = v.connector.Thread
	case v.lark != nil:
		chat = v.lark.FeedID
	case v.group != nil:
		chat = v.group.Thread
	}
	if v.source == "" || chat == "" {
		return ""
	}
	return v.source + "\n" + v.account + "\n" + chat
}

// carryNeedsYouMentions gives an item that was never decided the mentions that were decided on the other items of
// its chat. The owner can deal with an item without answering in the source (file it here, read it there); the next
// message of the chat then starts a new item, whichever way it comes in, and the connector still lists the old
// mention as unanswered. Without this the new item, which has no marker, would decide that mention a second time.
//
// It runs in a pass, with the inbox's lock held, before the item's first decision. Only the ids are taken over, and
// only from items of the same source, account and chat (mentionScope), where a message id means the same message.
// Nothing else of an old marker comes along: not when it alerted or whether the owner dealt with it, not its
// decisions or its push. So a mention that is new on the new item is decided as on any new item, however recently an
// old one alerted. An item that has a marker keeps it, and where no other item of the chat decided a mention (the
// rule was off, or the connector reported none) the item is left without one, as before. The newest
// NeedsYouMentionsMax are kept, the items decided last coming last.
func carryNeedsYouMentions[T comparable](h NeedsYouAlertHost[T], it T, v NeedsYouAlertItem) {
	scope := v.mentionScope()
	if *v.mark != nil || scope == "" {
		return
	}
	var before []*NeedsYouAlertMark
	for _, other := range h.items() {
		if o := h.view(other); other != it && *o.mark != nil && len((*o.mark).state.Mentions) > 0 && o.mentionScope() == scope {
			before = append(before, *o.mark)
		}
	}
	if len(before) == 0 {
		return
	}
	slices.SortFunc(before, func(a, b *NeedsYouAlertMark) int { return a.state.At.Compare(b.state.At) })
	mark := &NeedsYouAlertMark{}
	for _, old := range before {
		for _, j := range old.state.Mentions {
			if !slices.ContainsFunc(mark.state.Mentions, func(c needsYouMentionJudged) bool { return c.ID == j.ID }) {
				mark.judgeMentions([]string{j.ID}, needsYouMentionCarried, time.Time{})
			}
		}
	}
	*v.mark = mark
}

// needsYouMentionWhy is why a mention by a sender of class is not a colleague's.
func needsYouMentionWhy(class string) string {
	switch class {
	case needsYouSenderExternal:
		return NeedsYouAlertMentionerExternal
	case needsYouSenderBot:
		return NeedsYouAlertMentionerBot
	}
	return NeedsYouAlertMentionerUnknown
}

// needsYouMentionsFresh is the colleagues' mentions that were not decided yet, oldest first, or the reason there is
// none. reported is what the connector reported of the item's mentions, nil when it reported nothing; judged are the
// mentions decided before and quiet is the owner's do-not-alert list, which
// is matched against whoever mentioned the owner, not against whoever spoke last. The reason is the newest
// mention's: why that one is not a new colleague's mention.
func needsYouMentionsFresh(reported *needsYouMentions, judged []needsYouMentionJudged, quiet map[string]bool) (fresh []string, reason string) {
	switch {
	case reported == nil:
		return nil, NeedsYouAlertNoMessages
	case len(reported.list) == 0:
		return nil, NeedsYouAlertNoOpenMention
	}
	for _, m := range reported.list {
		switch {
		case m.class != needsYouSenderColleague:
			reason = needsYouMentionWhy(m.class)
		case NeedsYouAlertOnQuietList(quiet, m.sender):
			reason = NeedsYouAlertListed
		case slices.ContainsFunc(judged, func(j needsYouMentionJudged) bool { return j.ID == m.id }):
			reason = NeedsYouAlertMentionJudged
		default:
			fresh = append(fresh, m.id)
		}
	}
	if len(fresh) > 0 {
		return fresh, ""
	}
	return nil, reason
}

// needsYouMentionsRang is when a mention of the item last alerted the owner, zero when none did. Only a push known
// to have reached a device counts; with recorded, so does a mention that record mode wrote down as one that would
// have alerted, so that a record shows what the rule would do with the quiet time.
func needsYouMentionsRang(judged []needsYouMentionJudged, recorded bool) time.Time {
	var at time.Time
	for _, j := range judged {
		if (j.Verdict == NeedsYouDeliverySent || recorded && j.Verdict == NeedsYouAlertRecorded) && j.At.After(at) {
			at = j.At
		}
	}
	return at
}

// judgeMentions keeps verdict for the mentions ids, decided at at, with the ones decided before, and keeps the
// newest NeedsYouMentionsMax.
func (m *NeedsYouAlertMark) judgeMentions(ids []string, verdict string, at time.Time) {
	for _, id := range ids {
		m.state.Mentions = append(m.state.Mentions, needsYouMentionJudged{ID: id, Verdict: verdict, At: at})
	}
	if over := len(m.state.Mentions) - NeedsYouMentionsMax; over > 0 {
		m.state.Mentions = append([]needsYouMentionJudged(nil), m.state.Mentions[over:]...)
	}
}

// settleMentions writes down what became of the push asked for the mentions ids: only a mention still pending takes
// the verdict.
func (m *NeedsYouAlertMark) settleMentions(ids []string, verdict string) {
	for i := range m.state.Mentions {
		if j := &m.state.Mentions[i]; j.Verdict == NeedsYouAlertPending && slices.Contains(ids, j.ID) {
			j.Verdict = verdict
		}
	}
}

// needsYouPushVerdict is the verdict a decided mention takes from its push: a duplicate when the notifications log
// held the alert already, else what is known of where the push went. An inbox that does not say (delivery "") is
// read from the outcome, and a failure whose kind is not known is taken as one that may have rung.
func needsYouPushVerdict(outcome, delivery string, duplicate bool) string {
	switch {
	case duplicate:
		return NeedsYouAlertDuplicate
	case delivery != "":
		return delivery
	case outcome == NeedsYouAlertSent:
		return NeedsYouDeliverySent
	case outcome == NeedsYouAlertHeld:
		return NeedsYouDeliveryHeld
	}
	return NeedsYouDeliveryUnknown
}

// chatIDs are the ids of the item's chat as the owner's do-not-alert list has them.
func (v NeedsYouAlertItem) chatIDs() []string {
	var ids []string
	if v.lark != nil {
		ids = append(ids, v.lark.FeedID)
	}
	if v.group != nil {
		ids = append(ids, v.group.Thread)
	}
	if v.connector != nil {
		ids = append(ids, v.connector.Thread)
		for _, tag := range v.connector.Tags {
			if tag.Key == connectorwire.TagChat {
				ids = append(ids, tag.Value)
			}
		}
	}
	return ids
}

// decideNeedsYouMentions is the message-by-message decision for a group mention as the item is now: whether the
// owner is alerted, the reason, and the mentions the decision is made for (none when nothing new mentions the
// owner). recorded says that the decision is only written down. A mention is first looked for; the states that keep
// an item quiet (NeedsYouAlertBlock) are asked only when there is one, so a message that follows a mention never
// reaches them.
func decideNeedsYouMentions[T comparable](h NeedsYouAlertHost[T], it T, v NeedsYouAlertItem, owner string, quiet map[string]bool, born, now time.Time, recorded bool) (alert bool, reason string, fresh []string) {
	a := *v.mark
	var judged []needsYouMentionJudged
	if a != nil {
		judged = a.state.Mentions
	}
	fresh, reason = needsYouMentionsFresh(v.mentions, judged, quiet)
	if len(fresh) == 0 {
		return false, reason, nil
	}
	entered := v.arrivedAt
	if entered.IsZero() {
		entered = v.updatedAt
	}
	recent := false
	if rang := needsYouMentionsRang(judged, recorded); !rang.IsZero() {
		// The marker's Handled is about its own last alert: it speaks for this one only when that is not older.
		handled := v.read || !v.open || h.ownerActed(it, rang) || a.state.Handled && !a.state.AlertedAt.Before(rang)
		recent = NeedsYouAlertIsRecent(now, rang, handled)
	}
	block := NeedsYouAlertBlock(
		v.excluded,
		h.own(it, owner),
		NeedsYouAlertOwnerReplied(v.ownerResponse),
		false, // who mentioned the owner was judged above: the newest sender's word decides nothing in a group
		NeedsYouAlertOnQuietList(quiet, v.chatIDs()...),
		entered.Before(born),
		v.read,
		h.muted(it),
		v.autoAgent,
		recent,
	)
	if block != "" {
		return false, block, fresh
	}
	return true, NeedsYouAlertMention, fresh
}
