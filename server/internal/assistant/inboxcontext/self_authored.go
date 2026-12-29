package inboxcontext

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// AuthoredItem is what SelfAuthored reads of one inbox item.
type AuthoredItem struct {
	// Post: the item is from the assistant's own post source. Kind is the item's kind.
	Post bool
	Kind string
	// DoneBy is how the item was filed. RepliedOf is the item's Last when a state report recorded the owner's reply,
	// SentOf its Last when Persona sent a confirmed reply ("" for none), Last the newest message's position.
	DoneBy, RepliedOf, SentOf, Last string
	// Sender is the newest message's sender as the source names it.
	Sender string
	// Lark and Connector are the item's source blocks, nil without one.
	Lark      *assistantwire.InboxLark
	Connector *assistantwire.InboxConnector
	// MailAccount, MailFromEmail and MailFromName are a mail item's account name and its sender; "" without a mail
	// block.
	MailAccount, MailFromEmail, MailFromName string
}

// SelfAuthored returns true when the Inbox item was authored by the owner themselves or by Persona.
func SelfAuthored(it AuthoredItem, owner string, ownEmails []string) bool {
	if it.Post && it.Kind != DeploymentSkipKind {
		return true
	}
	if it.DoneBy == connector.DoneReplied || it.DoneBy == "replied" {
		return true
	}
	if it.RepliedOf != "" && it.Last != "" && it.RepliedOf == it.Last {
		return true
	}
	if it.SentOf != "" && it.Last != "" && it.SentOf == it.Last {
		return true
	}
	if it.Connector != nil {
		for _, tag := range it.Connector.Tags {
			if strings.EqualFold(strings.TrimSpace(tag.Key), "self") && strings.EqualFold(strings.TrimSpace(tag.Value), "true") {
				return true
			}
		}
	}

	matchesOwn := MatchOwnerAuthor(owner, ownEmails, it.MailAccount)

	if matchesOwn(it.Sender) {
		return true
	}
	if it.Lark != nil && matchesOwn(it.Lark.SenderID) {
		return true
	}
	if matchesOwn(it.MailFromEmail) || matchesOwn(it.MailFromName) {
		return true
	}
	if it.Connector != nil {
		// Prefer explicit event sender over object author tags (e.g., an MR's owner
		// when another reviewer or CI posts an event on that MR).
		hasExplicitSender := strings.TrimSpace(it.Sender) != ""
		for _, tag := range it.Connector.Tags {
			k := strings.ToLower(strings.TrimSpace(tag.Key))
			if k == "sender" && strings.TrimSpace(tag.Value) != "" {
				hasExplicitSender = true
				if matchesOwn(tag.Value) {
					return true
				}
			}
		}
		if !hasExplicitSender {
			for _, tag := range it.Connector.Tags {
				if strings.EqualFold(strings.TrimSpace(tag.Key), "author") && matchesOwn(tag.Value) {
					return true
				}
			}
		}
	}
	return false
}
