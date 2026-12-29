package inboxcontext

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// SelfAuthored says an item is the owner's own or Persona's by any one of: the assistant's own post (a deployment
// skip report is not one), a filing as replied, the newest message being the one the owner's reply or Persona's send
// was recorded for, a connector's self tag, or a sender that is one of the owner's identities. An object's author tag
// counts only when nothing names the event's own sender.
func TestSelfAuthored(t *testing.T) {
	tags := func(kv ...string) *assistantwire.InboxConnector {
		c := &assistantwire.InboxConnector{}
		for i := 0; i+1 < len(kv); i += 2 {
			c.Tags = append(c.Tags, connector.Tag{Key: kv[i], Value: kv[i+1]})
		}
		return c
	}
	const owner = "Owner Example"
	emails := []string{"owner@example.com"}
	for name, c := range map[string]struct {
		it   AuthoredItem
		want bool
	}{
		"nothing says so":                    {AuthoredItem{Sender: "Ann", Last: "5"}, false},
		"an empty item":                      {AuthoredItem{}, false},
		"the assistant's own post":           {AuthoredItem{Post: true, Kind: "note"}, true},
		"a deployment skip report":           {AuthoredItem{Post: true, Kind: DeploymentSkipKind}, false},
		"the kind alone":                     {AuthoredItem{Kind: "note"}, false},
		"filed as replied":                   {AuthoredItem{DoneBy: connector.DoneReplied, Sender: "Ann"}, true},
		"filed by the user":                  {AuthoredItem{DoneBy: "user", Sender: "Ann"}, false},
		"the owner's reply is the newest":    {AuthoredItem{RepliedOf: "5", Last: "5", Sender: "Ann"}, true},
		"a message after the reply":          {AuthoredItem{RepliedOf: "5", Last: "6", Sender: "Ann"}, false},
		"no position either side":            {AuthoredItem{Sender: "Ann"}, false},
		"Persona's send is the newest":       {AuthoredItem{SentOf: "5", Last: "5", Sender: "Ann"}, true},
		"a message after Persona's send":     {AuthoredItem{SentOf: "5", Last: "6", Sender: "Ann"}, false},
		"a self tag":                         {AuthoredItem{Sender: "Ann", Connector: tags(" Self ", " TRUE ")}, true},
		"a self tag that says no":            {AuthoredItem{Sender: "Ann", Connector: tags("self", "false")}, false},
		"the sender is the owner":            {AuthoredItem{Sender: "@owner example"}, true},
		"the sender's address":               {AuthoredItem{Sender: "Someone <OWNER@example.com>"}, true},
		"the Lark sender is the owner":       {AuthoredItem{Sender: "Ann", Lark: &assistantwire.InboxLark{SenderID: owner}}, true},
		"another Lark sender":                {AuthoredItem{Sender: "Ann", Lark: &assistantwire.InboxLark{SenderID: "ou_other"}}, false},
		"the mail is from the owner":         {AuthoredItem{Sender: "Ann", MailFromEmail: "owner@example.com"}, true},
		"the mail's sender name":             {AuthoredItem{Sender: "Ann", MailFromName: "owner example"}, true},
		"the mail is from its own account":   {AuthoredItem{Sender: "Ann", MailAccount: "second@example.com", MailFromEmail: "second@example.com"}, true},
		"an account name is not an address":  {AuthoredItem{Sender: "Ann", MailAccount: "Work", MailFromName: "Work"}, false},
		"another mail sender":                {AuthoredItem{Sender: "Ann", MailAccount: "second@example.com", MailFromEmail: "ann@example.com"}, false},
		"a sender tag names the owner":       {AuthoredItem{Sender: "Ann", Connector: tags("Sender", owner)}, true},
		"the author tag, no sender named":    {AuthoredItem{Connector: tags("Author", owner)}, true},
		"the author tag beside a sender":     {AuthoredItem{Sender: "Ann", Connector: tags("author", owner)}, false},
		"the author tag beside a sender tag": {AuthoredItem{Connector: tags("sender", "ci-bot", "author", owner)}, false},
		"an empty sender tag names nobody":   {AuthoredItem{Connector: tags("sender", " ", "author", owner)}, true},
		"other tags":                         {AuthoredItem{Sender: "Ann", Connector: tags("repo", owner)}, false},
	} {
		if got := SelfAuthored(c.it, owner, emails); got != c.want {
			t.Errorf("%s: SelfAuthored = %v, want %v", name, got, c.want)
		}
	}
	// Without an identity of the owner's, only the item's own state can say so.
	if SelfAuthored(AuthoredItem{Sender: "Ann", Connector: tags("author", "Ann")}, "", nil) {
		t.Error("an owner without identities matched a sender")
	}
	if !SelfAuthored(AuthoredItem{Sender: "Ann", SentOf: "5", Last: "5"}, "", nil) {
		t.Error("Persona's send as the newest message needs no identity of the owner's")
	}
}
