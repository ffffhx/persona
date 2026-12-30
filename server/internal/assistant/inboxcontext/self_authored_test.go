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
		"nothing says so":                    {AuthoredItem{sender: "Ann", last: "5"}, false},
		"an empty item":                      {AuthoredItem{}, false},
		"the assistant's own post":           {AuthoredItem{post: true, kind: "note"}, true},
		"a deployment skip report":           {AuthoredItem{post: true, kind: DeploymentSkipKind}, false},
		"the kind alone":                     {AuthoredItem{kind: "note"}, false},
		"filed as replied":                   {AuthoredItem{doneBy: connector.DoneReplied, sender: "Ann"}, true},
		"filed by the user":                  {AuthoredItem{doneBy: "user", sender: "Ann"}, false},
		"the owner's reply is the newest":    {AuthoredItem{repliedOf: "5", last: "5", sender: "Ann"}, true},
		"a message after the reply":          {AuthoredItem{repliedOf: "5", last: "6", sender: "Ann"}, false},
		"no position either side":            {AuthoredItem{sender: "Ann"}, false},
		"Persona's send is the newest":       {AuthoredItem{sentOf: "5", last: "5", sender: "Ann"}, true},
		"a message after Persona's send":     {AuthoredItem{sentOf: "5", last: "6", sender: "Ann"}, false},
		"a self tag":                         {AuthoredItem{sender: "Ann", connector: tags(" Self ", " TRUE ")}, true},
		"a self tag that says no":            {AuthoredItem{sender: "Ann", connector: tags("self", "false")}, false},
		"the sender is the owner":            {AuthoredItem{sender: "@owner example"}, true},
		"the sender's address":               {AuthoredItem{sender: "Someone <OWNER@example.com>"}, true},
		"the Lark sender is the owner":       {AuthoredItem{sender: "Ann", lark: &assistantwire.InboxLark{SenderID: owner}}, true},
		"another Lark sender":                {AuthoredItem{sender: "Ann", lark: &assistantwire.InboxLark{SenderID: "ou_other"}}, false},
		"the mail is from the owner":         {AuthoredItem{sender: "Ann", mailFromEmail: "owner@example.com"}, true},
		"the mail's sender name":             {AuthoredItem{sender: "Ann", mailFromName: "owner example"}, true},
		"the mail is from its own account":   {AuthoredItem{sender: "Ann", mailAccount: "second@example.com", mailFromEmail: "second@example.com"}, true},
		"an account name is not an address":  {AuthoredItem{sender: "Ann", mailAccount: "Work", mailFromName: "Work"}, false},
		"another mail sender":                {AuthoredItem{sender: "Ann", mailAccount: "second@example.com", mailFromEmail: "ann@example.com"}, false},
		"a sender tag names the owner":       {AuthoredItem{sender: "Ann", connector: tags("Sender", owner)}, true},
		"the author tag, no sender named":    {AuthoredItem{connector: tags("Author", owner)}, true},
		"the author tag beside a sender":     {AuthoredItem{sender: "Ann", connector: tags("author", owner)}, false},
		"the author tag beside a sender tag": {AuthoredItem{connector: tags("sender", "ci-bot", "author", owner)}, false},
		"an empty sender tag names nobody":   {AuthoredItem{connector: tags("sender", " ", "author", owner)}, true},
		"other tags":                         {AuthoredItem{sender: "Ann", connector: tags("repo", owner)}, false},
	} {
		if got := SelfAuthored(c.it, owner, emails); got != c.want {
			t.Errorf("%s: SelfAuthored = %v, want %v", name, got, c.want)
		}
	}
	// Without an identity of the owner's, only the item's own state can say so.
	if SelfAuthored(AuthoredItem{sender: "Ann", connector: tags("author", "Ann")}, "", nil) {
		t.Error("an owner without identities matched a sender")
	}
	if !SelfAuthored(AuthoredItem{sender: "Ann", sentOf: "5", last: "5"}, "", nil) {
		t.Error("Persona's send as the newest message needs no identity of the owner's")
	}
}

// Authored and its steps put each value in its own field, in whatever order the steps come: every value here is
// different, so one that landed in another field shows.
func TestAuthoredPutsEachValueInItsField(t *testing.T) {
	lark, conn := &assistantwire.InboxLark{SenderID: "ou_x"}, &assistantwire.InboxConnector{}
	from := assistantwire.MailAddress{Name: "from name", Email: "from@example.com"}
	want := AuthoredItem{post: true, kind: "kind", doneBy: "done by", repliedOf: "replied of", sentOf: "sent of", last: "last",
		sender: "sender", lark: lark, connector: conn, mailAccount: "account", mailFromEmail: "from@example.com", mailFromName: "from name"}
	for name, got := range map[string]AuthoredItem{
		"in the order the inbox uses": Authored("sender", lark, conn).OfKind("kind", true).FiledBy("done by").RepliedAt("replied of").
			NewestAt("last").SentAt("sent of").Mail("account", from),
		"in another order": Authored("sender", lark, conn).Mail("account", from).SentAt("sent of").NewestAt("last").
			RepliedAt("replied of").FiledBy("done by").OfKind("kind", true),
	} {
		if got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	if got, want := Authored("sender", nil, nil), (AuthoredItem{sender: "sender"}); got != want {
		t.Errorf("Authored alone = %+v, want %+v", got, want)
	}
	if got, want := Authored("", nil, nil).OfKind("kind", false), (AuthoredItem{kind: "kind"}); got != want {
		t.Errorf("a kind that is not a post = %+v, want %+v", got, want)
	}
}
