package inboxcontext

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Needs-you alerts: when an inbox item enters "Needs you" the inbox decides once, for the messages the item holds
// then, whether the owner's devices are alerted, and writes that decision and its reason on the item's handling chain.
// This file holds the rules and the copy, needs_you_alert_pass.go the pass; the inbox holds the items and hands
// them to the pass.
//
// Scope, first version: a direct chat with a person, and a group message that mentions the owner by name. Everything
// else is recorded with the reason it stayed quiet.
//
// Besides entering "Needs you", an open item that a processing conversation takes new messages for is decided for
// each new direct message or mention it receives, whatever tier it had: such a message is handed to the conversation
// and never sorted again, so the item's section alone would never say that the owner was just asked something
// (NeedsYouAlertForConversation).
//
// A direct chat stays quiet when the connector identifies the sender as external: a connector may say that the sender
// of the newest message is outside the owner's organization (connectorwire.InboxThing.SenderExternal), and a direct
// chat with such a sender is written down with NeedsYouAlertExternal. A connector may also say, message by message,
// what kind of sender wrote each unanswered message (connectorwire.InboxThing.Messages). A direct chat whose newest
// message a bot or an outside contact wrote stays quiet, and a Feishu direct chat alerts only for a sender whose
// kind is a colleague's: without a kind it is written down with NeedsYouAlertSenderUnknown, also when the connector
// says the sender is not external, which an application of the owner's organization is not either
// (NeedsYouAlertDirectSender). In a direct chat of another source a sender without a kind remains eligible, which
// alerts as it did before the field, whoever the sender is.
//
// A group mention is never judged by that word (NeedsYouAlertSenderExternal). It is about whoever spoke last, and a
// group item is a mention for any unanswered message that mentions the owner, so the last speaker need not be the one
// who mentioned them: staying quiet for an outside speaker would lose a colleague's mention that an outside contact
// answered, and a colleague speaking last does not make the mention a colleague's. Until a connector says who
// mentioned the owner, a group mention alerts whoever wrote it, an outside contact too. That is a known gap, not an
// exclusion: record mode writes such an item down as a mention, and the do-not-alert list is what keeps a chat quiet.
//
// An item whose newest message the owner already answered in the source stays quiet too (NeedsYouAlertReplied): the
// connector's report of the reply can arrive before the decision is made.
//
// What the stored item cannot tell, and what follows from it:
//   - A chat connector may write every one-to-one chat as a direct message, a bot's too (larkx does: only its group
//     readers know a member is a bot), and a connector that does not report SenderExternal leaves every sender not
//     known. The owner therefore keeps a do-not-alert list of sender and chat ids (ParseNeedsYouAlertQuietList, read
//     by the inbox from its configuration, empty by default): a listed one stays quiet with NeedsYouAlertListed. In
//     a Feishu direct chat a sender without a confirmed kind stays quiet; elsewhere it is alerted like a colleague.
//     A connector that reports a bot's kind for the newest message keeps the chat quiet in every source; one that
//     hands a bot over as a direct chat without a kind is alerted outside Feishu unless it is listed, since nothing
//     on the item says it is a bot. Record mode shows which chats belong on the list before anything rings.
//   - A personal mention is known from the Lark block (AtMe; AtAll is the at-all), or from a connector whose
//     "mention" kind is the owner's own mention and never an at-all (needsYouMentionSources). Any other item whose
//     connector calls it a mention may be an at-all, so it stays quiet (NeedsYouAlertMentionUnverified).
//   - A mention is kept while the item is open: once the owner was mentioned, later messages of the same open item
//     alert too, whether or not they mention the owner.
//   - A bot that posts in a group is not told apart from a person either: only a direct bot chat of a connector
//     that says so has the bot kind.

// Modes of the alert (the inbox reads its mode from its environment).
const (
	NeedsYouAlertModeOff    = ""       // nothing is decided or written
	NeedsYouAlertModeRecord = "record" // the decision is written on the chain, no device is alerted
	NeedsYouAlertModeOn     = "on"     // the decision is written and the devices are alerted
)

// ParseNeedsYouAlertMode reads a mode as configured; anything unknown is off.
func ParseNeedsYouAlertMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case NeedsYouAlertModeRecord:
		return NeedsYouAlertModeRecord
	case NeedsYouAlertModeOn, "1", "true":
		return NeedsYouAlertModeOn
	}
	return NeedsYouAlertModeOff
}

// Why an item is alerted, or stays quiet (the marker's and the chain entry's reason).
const (
	NeedsYouAlertDM      = "dm"      // alerted: a direct chat with a person
	NeedsYouAlertMention = "mention" // alerted: a group message that mentions the owner by name

	NeedsYouAlertBot               = "bot"
	NeedsYouAlertMail              = "mail"
	NeedsYouAlertNotChat           = "not_chat"
	NeedsYouAlertAtAll             = "at_all"
	NeedsYouAlertGroupNoMention    = "group_no_mention"
	NeedsYouAlertMentionUnverified = "mention_unverified"
	NeedsYouAlertExcluded          = "excluded"
	NeedsYouAlertListed            = "listed"
	NeedsYouAlertOwn               = "own"
	NeedsYouAlertReplied           = "replied"        // the owner answered the newest message in the source already
	NeedsYouAlertExternal          = "external"       // a direct chat whose sender the connector says is outside the owner's organization
	NeedsYouAlertSenderUnknown     = "sender_unknown" // a Feishu direct chat whose connector did not say who the sender is
	NeedsYouAlertOld               = "old"
	NeedsYouAlertRead              = "read"
	NeedsYouAlertMuted             = "muted"
	NeedsYouAlertAutoAgent         = "auto_agent"
	NeedsYouAlertRecent            = "recent"
	NeedsYouAlertDuplicate         = "duplicate"
)

// NeedsYouAlertCooldown is how long an item that alerted the owner stays quiet for further messages while the owner
// has not dealt with it (no reply, not read, not filed): someone who sends three messages in a row rings once. After
// it, a new message of a still untouched item may alert again; once the owner dealt with the item, the next message
// is a new occasion and alerts whatever the time.
const NeedsYouAlertCooldown = 10 * time.Minute

// NeedsYouAlertIsRecent says whether an alert at alertedAt (zero for none) still keeps the item quiet at now.
func NeedsYouAlertIsRecent(now, alertedAt time.Time, handledSince bool) bool {
	return !alertedAt.IsZero() && !handledSince && now.Sub(alertedAt) < NeedsYouAlertCooldown
}

// What became of one decision (the marker's outcome). Of a push that was asked for it says only what is known
// (needsYouAlertPushShown): sent when the hub handed it to a device, queued while the assistant or the hub keeps it
// for later, held when a rule of the hub's kept it back, not sent when no device takes it or the hub dropped it,
// failed when it could not be asked for or was refused, and unknown (NeedsYouAlertUnknown) when nothing says. A
// queued push the hub answers later keeps this outcome: what the hub answered is one more entry of the item
// (NeedsYouAlertLaterSent and the outcomes beside it, needs_you_alert_later.go), never a marker's outcome.
const (
	NeedsYouAlertSkipped  = "skipped"  // out of scope or kept quiet by the item's state
	NeedsYouAlertRecorded = "recorded" // in scope, record-only mode
	NeedsYouAlertPending  = "pending"  // in scope, the push is on its way
	NeedsYouAlertSent     = "sent"
	NeedsYouAlertHeld     = "held"
	NeedsYouAlertFailed   = "failed"
	NeedsYouAlertQueued   = "queued"
	NeedsYouAlertNotSent  = "not_sent"
)

// The item kinds the scope reads, as the inbox and its connectors write them.
const (
	needsYouKindDM      = "dm"
	needsYouKindMention = "mention"
	needsYouKindGroup   = "group"
	needsYouKindMail    = "mail"
)

// needsYouMentionSources are the connectors whose "mention" kind attests the owner's own mention: the larkx chat
// connector writes a group thing as a mention only while an unanswered message in it mentions the owner, and does not
// count an at-all as one. Another connector's "mention" may include an at-all (the hub copies the kind as it comes).
var needsYouMentionSources = map[string]bool{"larkx": true}

// NeedsYouAlertScope says whether an item of this shape is one the owner is alerted for, and why (or why not).
// source is the item's source (its connector's id), mail an item with a mail block, otherBlock one with a document
// or feed block. A connector's own block is not one: a chat connector's items carry it too, and their kind decides.
func NeedsYouAlertScope(source, kind string, lark *assistantwire.InboxLark, mail, otherBlock bool) (alert bool, reason string) {
	switch {
	case strings.HasPrefix(kind, "bot"): // "bot", and a connector's bot hand-off
		return false, NeedsYouAlertBot
	case mail || kind == needsYouKindMail:
		return false, NeedsYouAlertMail
	case otherBlock:
		return false, NeedsYouAlertNotChat
	}
	if lark != nil {
		switch {
		case lark.IsGroup && lark.AtMe:
			return true, NeedsYouAlertMention
		case lark.IsGroup && lark.AtAll:
			return false, NeedsYouAlertAtAll
		case lark.IsGroup:
			return false, NeedsYouAlertGroupNoMention
		case kind == needsYouKindDM:
			return true, NeedsYouAlertDM
		}
		return false, NeedsYouAlertNotChat
	}
	switch kind {
	case needsYouKindDM:
		return true, NeedsYouAlertDM
	case needsYouKindMention:
		if needsYouMentionSources[source] {
			return true, NeedsYouAlertMention
		}
		return false, NeedsYouAlertMentionUnverified
	case needsYouKindGroup:
		return false, NeedsYouAlertGroupNoMention
	}
	return false, NeedsYouAlertNotChat
}

// ParseNeedsYouAlertQuietList reads the owner's do-not-alert list as configured: the ids of senders and chats
// (external contacts, bots that a connector hands over as direct chats) separated by commas or white space,
// compared exactly. It is empty by default; the ids are the source's own (a sender's id as the item's sender tag
// has it, a chat's as its chat tag or thread has it), never names.
func ParseNeedsYouAlertQuietList(raw string) map[string]bool {
	ids := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' || r == '\r' })
	if len(ids) == 0 {
		return nil
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// NeedsYouAlertOnQuietList says whether one of an item's ids (its sender's, its chat's) is on the list.
func NeedsYouAlertOnQuietList(list map[string]bool, ids ...string) bool {
	if len(list) == 0 {
		return false
	}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && list[id] {
			return true
		}
	}
	return false
}

// NeedsYouAlertForConversation says whether an open item that is not in "Needs you" is still decided for its newest
// message: a processing conversation takes the item's new messages (so none of them is sorted into a tier again) and
// the item's shape is one the owner is alerted for (NeedsYouAlertScope: a direct message, or a mention of the owner).
func NeedsYouAlertForConversation(open, conversationTakesNewMessages, inScope bool) bool {
	return open && conversationTakesNewMessages && inScope
}

// NeedsYouAlertSenderExternal says whether a connector's word on the newest message's sender keeps an item quiet.
// scopeReason is the scope's answer for the item (NeedsYouAlertScope). Only a direct chat is judged by it, where the
// newest sender is the other side of the chat, and only when the connector says that sender is outside the owner's
// organization: not known (nil) is not external. In a group mention the newest sender may be someone answering the
// one who mentioned the owner, so the word decides nothing there, whatever it says.
func NeedsYouAlertSenderExternal(scopeReason string, senderExternal *bool) bool {
	return scopeReason == NeedsYouAlertDM && senderExternal != nil && *senderExternal
}

// needsYouFeishuSources are the sources whose chats are Feishu's (Lark's): the built-in reader, the built-in CLI
// source and the larkx chat connector. An item with a Lark block is one too, whatever its source is called. A direct
// chat of theirs alerts only for a sender the connector confirmed as a colleague (NeedsYouAlertDirectSender).
var needsYouFeishuSources = map[string]bool{"lark": true, "larkcli": true, "larkx": true}

// NeedsYouAlertOwnerReplied says whether the evidence an item holds of the owner's own move in the source (r, nil for
// none) is a written reply to its newest message. The item holds a reply only while that message is its newest: a
// later message of the other side takes the evidence off, so the next one is decided like any other. A reaction is
// not an answer here.
func NeedsYouAlertOwnerReplied(r *connectorwire.OwnerResponse) bool {
	return r != nil && r.Kind == connectorwire.OwnerResponseReply && r.Position != ""
}

// NeedsYouAlertBlock is the first state that keeps an in-scope item quiet, "" when none does: the source's visibility
// boundary excludes it, its newest content is the owner's or Persona's own, the owner answered its newest message in
// the source already, it is a direct chat whose sender is known to be outside the owner's organization
// (NeedsYouAlertSenderExternal), its sender or chat is on the owner's do-not-alert list, it waited since before this
// process started (a restart or the first rollout never
// alerts for what was already there), it was read elsewhere, it is muted, the alert of an auto-started Agent's
// result covers it, or it alerted moments ago and the owner has not dealt with it yet (NeedsYouAlertIsRecent).
func NeedsYouAlertBlock(excluded, own, replied, external, listed, old, read, muted, autoAgent, recent bool) string {
	switch {
	case excluded:
		return NeedsYouAlertExcluded
	case own:
		return NeedsYouAlertOwn
	case replied:
		return NeedsYouAlertReplied
	case external:
		return NeedsYouAlertExternal
	case listed:
		return NeedsYouAlertListed
	case old:
		return NeedsYouAlertOld
	case read:
		return NeedsYouAlertRead
	case muted:
		return NeedsYouAlertMuted
	case autoAgent:
		return NeedsYouAlertAutoAgent
	case recent:
		return NeedsYouAlertRecent
	}
	return ""
}

// NeedsYouAlertID is the alert's notification id for an item holding the messages up to last: the same item and
// messages always give the same id, so a repeat replaces the notice on the phone and is refused by the log's claim.
// The log's records carry the item's id beside it, and the chain entry carries this id: each is found from the other.
func NeedsYouAlertID(itemID, last string) string {
	sum := sha256.Sum256([]byte(last))
	return "inbox-needs-you-" + itemID + "-" + hex.EncodeToString(sum[:6])
}

// NeedsYouAlertChainCopy is the chain entry of one decision: text says what happened, detail why, with what the hub
// answered (a hold's reason, a failure) and the notification's id when a push was asked for.
func NeedsYouAlertChainCopy(l i18n.Lang, outcome, reason, hubSaid, notificationID string) (text, detail string) {
	switch outcome {
	case NeedsYouAlertSent:
		text = i18n.T(l, "assistant-inbox_chain.alert_sent")
	case NeedsYouAlertRecorded:
		text = i18n.T(l, "assistant-inbox_chain.alert_recorded")
	case NeedsYouAlertHeld:
		text = i18n.T(l, "assistant-inbox_chain.alert_held")
	case NeedsYouAlertFailed:
		text = i18n.T(l, "assistant-inbox_chain.alert_failed")
	case NeedsYouAlertUnknown:
		text = i18n.T(l, "assistant-inbox_chain.alert_unknown")
	case NeedsYouAlertQueued:
		text = i18n.T(l, "assistant-inbox_chain.alert_queued")
	case NeedsYouAlertNotSent:
		text = i18n.T(l, "assistant-inbox_chain.alert_not_sent")
	case NeedsYouAlertLaterSent:
		text = i18n.T(l, "assistant-inbox_chain.alert_later_sent")
	case NeedsYouAlertLaterKept:
		text = i18n.T(l, "assistant-inbox_chain.alert_later_kept")
	case NeedsYouAlertLaterHeld:
		text = i18n.T(l, "assistant-inbox_chain.alert_later_held")
	case NeedsYouAlertLaterNotSent:
		text = i18n.T(l, "assistant-inbox_chain.alert_later_not_sent")
	case NeedsYouAlertLaterUnknown:
		text = i18n.T(l, "assistant-inbox_chain.alert_later_unknown")
	default:
		text = i18n.T(l, "assistant-inbox_chain.alert_skipped")
	}
	parts := []string{needsYouAlertWhy(l, reason)}
	for _, p := range []string{hubSaid, notificationID} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return text, strings.Join(parts, " · ")
}

func needsYouAlertWhy(l i18n.Lang, reason string) string {
	switch reason {
	case NeedsYouAlertDM:
		return i18n.T(l, "assistant-inbox_chain.alert_why_dm")
	case NeedsYouAlertMention:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mention")
	case NeedsYouAlertBot:
		return i18n.T(l, "assistant-inbox_chain.alert_why_bot")
	case NeedsYouAlertMail:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mail")
	case NeedsYouAlertAtAll:
		return i18n.T(l, "assistant-inbox_chain.alert_why_at_all")
	case NeedsYouAlertGroupNoMention:
		return i18n.T(l, "assistant-inbox_chain.alert_why_group_no_mention")
	case NeedsYouAlertMentionUnverified:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mention_unverified")
	case NeedsYouAlertExcluded:
		return i18n.T(l, "assistant-inbox_chain.alert_why_excluded")
	case NeedsYouAlertListed:
		return i18n.T(l, "assistant-inbox_chain.alert_why_listed")
	case NeedsYouAlertOwn:
		return i18n.T(l, "assistant-inbox_chain.alert_why_own")
	case NeedsYouAlertReplied:
		return i18n.T(l, "assistant-inbox_chain.alert_why_replied")
	case NeedsYouAlertExternal:
		return i18n.T(l, "assistant-inbox_chain.alert_why_external")
	case NeedsYouAlertSenderUnknown:
		return i18n.T(l, "assistant-inbox_chain.alert_why_sender_unknown")
	case NeedsYouAlertOld:
		return i18n.T(l, "assistant-inbox_chain.alert_why_old")
	case NeedsYouAlertRead:
		return i18n.T(l, "assistant-inbox_chain.alert_why_read")
	case NeedsYouAlertMuted:
		return i18n.T(l, "assistant-inbox_chain.alert_why_muted")
	case NeedsYouAlertAutoAgent:
		return i18n.T(l, "assistant-inbox_chain.alert_why_auto_agent")
	case NeedsYouAlertRecent:
		return i18n.T(l, "assistant-inbox_chain.alert_why_recent")
	case NeedsYouAlertDuplicate:
		return i18n.T(l, "assistant-inbox_chain.alert_why_duplicate")
	case NeedsYouAlertNoMessages:
		return i18n.T(l, "assistant-inbox_chain.alert_why_no_messages")
	case NeedsYouAlertNoOpenMention:
		return i18n.T(l, "assistant-inbox_chain.alert_why_no_open_mention")
	case NeedsYouAlertMentionerExternal:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mentioner_external")
	case NeedsYouAlertMentionerBot:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mentioner_bot")
	case NeedsYouAlertMentionerUnknown:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mentioner_unknown")
	case NeedsYouAlertMentionJudged:
		return i18n.T(l, "assistant-inbox_chain.alert_why_mention_judged")
	}
	return i18n.T(l, "assistant-inbox_chain.alert_why_not_chat")
}
