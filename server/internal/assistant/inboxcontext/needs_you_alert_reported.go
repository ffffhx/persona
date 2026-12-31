package inboxcontext

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// What a connector said of who wrote an item's unanswered messages, as the item keeps it for the needs-you alert
// (connectorwire.InboxThing Messages). The alert reads two things from it: which unanswered messages mention the
// owner by name and who wrote each (the message-by-message rule for group mentions, needs_you_alert_mentions.go),
// and who wrote the newest one (a direct chat, NeedsYouAlertDirectSender). A sender has a kind only where the
// connector confirmed one: nobody is taken for a colleague because nothing says otherwise.
//
// The item keeps its own copy with each move, beside the connector's word on the newest sender (SenderExternal):
// true outside the owner's organization, false not outside it, nil not known. A move never inherits either from the
// move before it, so a connector that stops reporting leaves nothing behind. Both are persisted and never listed.

// needsYouReported is the stored form of one reported message: its id, whether it mentions the owner by name, its
// sender's id as the source has it and the kind the connector confirmed, "" when it confirmed none.
type needsYouReported struct {
	ID        string `json:"id"`
	Mentioned bool   `json:"mentioned,omitempty"`
	Sender    string `json:"sender,omitempty"`
	Kind      string `json:"kind,omitempty"`
}

// NeedsYouAlertMessages is what a connector said of an item's unanswered messages, oldest first: nil on an item
// whose connector said nothing. It wraps the stored form without exporting struct fields, as NeedsYouAlertMark does.
type NeedsYouAlertMessages struct{ list []needsYouReported }

// MarshalJSON implements json.Marshaler for NeedsYouAlertMessages.
func (m NeedsYouAlertMessages) MarshalJSON() ([]byte, error) { return json.Marshal(m.list) }

// UnmarshalJSON implements json.Unmarshaler for NeedsYouAlertMessages.
func (m *NeedsYouAlertMessages) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &m.list)
}

// NeedsYouAlertSenders is an item's own copy of what a connector's thing says of its senders: the word on the newest
// one (external) and the unanswered messages, nil for a thing that names none. Every message is kept in its place,
// one without an id too: the newest message is the last one whatever it lacks, so a direct chat is never judged by
// the sender of a message before it. A kind the hub does not know is not a kind, and the newest NeedsYouMentionsMax
// messages are kept.
func NeedsYouAlertSenders(external *bool, messages []connectorwire.ThingMessage) (*bool, *NeedsYouAlertMessages) {
	if external != nil {
		word := *external
		external = &word
	}
	if len(messages) == 0 {
		return external, nil
	}
	if len(messages) > NeedsYouMentionsMax {
		messages = messages[len(messages)-NeedsYouMentionsMax:]
	}
	list := make([]needsYouReported, 0, len(messages))
	for _, m := range messages {
		kind := m.SenderKind
		switch kind {
		case connectorwire.ThingSenderColleague, connectorwire.ThingSenderExternal, connectorwire.ThingSenderBot:
		default:
			kind = ""
		}
		list = append(list, needsYouReported{ID: m.ID, Mentioned: m.Mentioned, Sender: m.SenderID, Kind: kind})
	}
	return external, &NeedsYouAlertMessages{list: list}
}

// With is the item's copy for its next move: what the connector's thing says now (NeedsYouAlertSenders). Nothing of
// the copy before, the receiver, is kept: a move never inherits what was said of the move before it.
func (*NeedsYouAlertMessages) With(external *bool, messages []connectorwire.ThingMessage) (*bool, *NeedsYouAlertMessages) {
	return NeedsYouAlertSenders(external, messages)
}

// Messages adds what the connector said of the item's unanswered messages, nil when it said nothing: the mentions
// the message-by-message rule decides, and the kind of whoever wrote the newest message. A mention is decided by its
// message's id, so a mentioning message that came without one is none; the newest message is the last one reported,
// with or without an id.
func (v NeedsYouAlertItem) Messages(m *NeedsYouAlertMessages) NeedsYouAlertItem {
	if m == nil || len(m.list) == 0 {
		return v
	}
	v.mentions = &needsYouMentions{}
	for _, r := range m.list {
		if r.Mentioned && r.ID != "" {
			v.mentions.list = append(v.mentions.list, needsYouMention{id: r.ID, sender: r.Sender, class: r.Kind})
		}
	}
	v.newestKind = m.list[len(m.list)-1].Kind
	return v
}

// NeedsYouAlertDirectSender is why a direct chat stays quiet for whoever wrote its newest message, "" when it does
// not. scopeReason is the scope's answer for the item (NeedsYouAlertScope): only a direct chat is judged here, where
// the newest sender is the other side of the chat. kind is what the connector confirmed of that sender, "" when it
// confirmed nothing (an older connector, one that cannot tell, or a message it reported without a kind).
//
// A bot's chat and an outside contact's stay quiet in every source. A Feishu direct chat (needsYouFeishuSources, or
// an item with a Lark block) alerts only for a confirmed colleague: with no kind it is written down with
// NeedsYouAlertSenderUnknown. The connector's word that the sender is not outside the organization (SenderExternal
// false) confirms nobody, since an application of the owner's organization is not outside it either. In a direct chat
// of another source a sender without a kind remains eligible, as before the kinds.
func NeedsYouAlertDirectSender(scopeReason, source string, larkBlock bool, kind string) string {
	if scopeReason != NeedsYouAlertDM {
		return ""
	}
	switch kind {
	case needsYouSenderColleague:
		return ""
	case needsYouSenderBot:
		return NeedsYouAlertBot
	case needsYouSenderExternal:
		return NeedsYouAlertExternal
	}
	if larkBlock || needsYouFeishuSources[source] {
		return NeedsYouAlertSenderUnknown
	}
	return ""
}
