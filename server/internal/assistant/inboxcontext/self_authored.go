package inboxcontext

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// AuthoredItem is what SelfAuthored reads of one inbox item. Its fields are private (the domain rules'
// app-exported-record): Authored starts one and each step after it names the one thing it adds, so no two values of
// a kind sit side by side in a call.
type AuthoredItem struct {
	// post: the item is from the assistant's own post source. kind is the item's kind.
	post bool
	kind string
	// doneBy is how the item was filed. repliedOf is the item's last when a state report recorded the owner's reply,
	// sentOf its last when Persona sent a confirmed reply ("" for none), last the newest message's position.
	doneBy, repliedOf, sentOf, last string
	// sender is the newest message's sender as the source names it.
	sender string
	// lark and connector are the item's source blocks, nil without one.
	lark      *assistantwire.InboxLark
	connector *assistantwire.InboxConnector
	// mailAccount, mailFromEmail and mailFromName are a mail item's account name and its sender; "" without a mail
	// block.
	mailAccount, mailFromEmail, mailFromName string
}

// Authored is an item by the newest message's sender as the source names it and the item's Lark and connector
// blocks, nil without one.
func Authored(sender string, lark *assistantwire.InboxLark, connector *assistantwire.InboxConnector) AuthoredItem {
	return AuthoredItem{sender: sender, lark: lark, connector: connector}
}

// OfKind adds the item's kind and whether the item is from the assistant's own post source.
func (it AuthoredItem) OfKind(kind string, post bool) AuthoredItem {
	it.kind, it.post = kind, post
	return it
}

// FiledBy adds how the item was filed.
func (it AuthoredItem) FiledBy(doneBy string) AuthoredItem {
	it.doneBy = doneBy
	return it
}

// NewestAt adds the newest message's position.
func (it AuthoredItem) NewestAt(last string) AuthoredItem {
	it.last = last
	return it
}

// RepliedAt adds the position a state report recorded the owner's reply at.
func (it AuthoredItem) RepliedAt(repliedOf string) AuthoredItem {
	it.repliedOf = repliedOf
	return it
}

// SentAt adds the position Persona sent a confirmed reply at.
func (it AuthoredItem) SentAt(sentOf string) AuthoredItem {
	it.sentOf = sentOf
	return it
}

// Mail adds a mail item's account name and its sender.
func (it AuthoredItem) Mail(account string, from assistantwire.MailAddress) AuthoredItem {
	it.mailAccount, it.mailFromEmail, it.mailFromName = account, from.Email, from.Name
	return it
}

// SelfAuthored returns true when the Inbox item was authored by the owner themselves or by Persona.
func SelfAuthored(it AuthoredItem, owner string, ownEmails []string) bool {
	if it.post && it.kind != DeploymentSkipKind {
		return true
	}
	if it.doneBy == connector.DoneReplied || it.doneBy == "replied" {
		return true
	}
	if it.repliedOf != "" && it.last != "" && it.repliedOf == it.last {
		return true
	}
	if it.sentOf != "" && it.last != "" && it.sentOf == it.last {
		return true
	}
	if it.connector != nil {
		for _, tag := range it.connector.Tags {
			if strings.EqualFold(strings.TrimSpace(tag.Key), "self") && strings.EqualFold(strings.TrimSpace(tag.Value), "true") {
				return true
			}
		}
	}

	matchesOwn := MatchOwnerAuthor(owner, ownEmails, it.mailAccount)

	if matchesOwn(it.sender) {
		return true
	}
	if it.lark != nil && matchesOwn(it.lark.SenderID) {
		return true
	}
	if matchesOwn(it.mailFromEmail) || matchesOwn(it.mailFromName) {
		return true
	}
	if it.connector != nil {
		// Prefer explicit event sender over object author tags (e.g., an MR's owner
		// when another reviewer or CI posts an event on that MR).
		hasExplicitSender := strings.TrimSpace(it.sender) != ""
		for _, tag := range it.connector.Tags {
			k := strings.ToLower(strings.TrimSpace(tag.Key))
			if k == "sender" && strings.TrimSpace(tag.Value) != "" {
				hasExplicitSender = true
				if matchesOwn(tag.Value) {
					return true
				}
			}
		}
		if !hasExplicitSender {
			for _, tag := range it.connector.Tags {
				if strings.EqualFold(strings.TrimSpace(tag.Key), "author") && matchesOwn(tag.Value) {
					return true
				}
			}
		}
	}
	return false
}
