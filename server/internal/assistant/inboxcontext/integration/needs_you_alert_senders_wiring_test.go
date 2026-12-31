package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// What a connector says of each unanswered message reaches the alert through a round as it is wired: the thing's
// messages are kept with the item, and the decision is read from the stored item. The things have the shape the larkx
// connector writes (the kind, the newest move, one entry per unanswered message, oldest first); every id, sender and
// chat is made up, and the colleague's kind is written by hand, since no connector confirms one yet.
//
// A direct chat is decided by who wrote its newest message, never by the word that the sender is not outside the
// organization, and never by the sender of a message before the newest. A group mention is decided message by
// message (its own switch on): by the message that mentions the owner and by that message's sender, whoever spoke
// last. The alert only records here, so nothing is pushed.
func TestNeedsYouAlertReadsWhoWroteEachMessage(t *testing.T) {
	t.Setenv(inboxcontext.NeedsYouAlertByMessageEnv, "on")
	st := newDraftServiceMemStore()
	svc, hub := newAlertWiring(t, "record", st)
	const colleague, outside, bot = connectorwire.ThingSenderColleague, connectorwire.ThingSenderExternal, connectorwire.ThingSenderBot
	msg := func(id, sender, kind string, mentioned bool) connectorwire.ThingMessage {
		return connectorwire.ThingMessage{ID: id, Mentioned: mentioned, SenderID: sender, SenderKind: kind}
	}
	says := func(messages ...connectorwire.ThingMessage) func(*connector.InboxThing) {
		return func(thing *connector.InboxThing) { thing.Messages = messages }
	}
	want := func(round string, decisions map[string]string) {
		t.Helper()
		for thread, reason := range decisions {
			outcome := inboxcontext.NeedsYouAlertSkipped
			if reason == inboxcontext.NeedsYouAlertDM || reason == inboxcontext.NeedsYouAlertMention {
				outcome = inboxcontext.NeedsYouAlertRecorded
			}
			mark := storedAlertItem(t, st, thread, alertDecided(round)).NeedsYouAlert
			if mark.Outcome() != outcome || mark.Reason() != reason {
				t.Errorf("%s, message %s: decided %s/%s, want %s/%s", thread, round, mark.Outcome(), mark.Reason(), outcome, reason)
			}
		}
	}

	collectAlertThings(t, svc,
		alertThing("dm-colleague", assistant.KindDM, "100", nil),
		// An older connector: it says the sender is not outside, and nothing of the messages.
		alertThing("dm-old-connector", assistant.KindDM, "100", says()),
		// An application of the owner's organization is not outside it either.
		alertThing("dm-same-org-bot", assistant.KindDM, "100", says(msg("m1", "app-1", bot, false))),
		// The newest message has no id, and its sender no kind or a bot's: the colleague before it is not borrowed.
		alertThing("dm-newest-not-known", assistant.KindDM, "100", says(msg("m1", "sender-a", colleague, false), msg("", "sender-b", "", false))),
		alertThing("dm-newest-bot", assistant.KindDM, "100", says(msg("m1", "sender-a", colleague, false), msg("", "app-1", bot, false))),

		// A colleague mentions the owner and a bot answers; and the other way round.
		alertThing("g-colleague-then-bot", assistant.KindMention, "100", says(msg("m1", "sender-a", colleague, true), msg("m2", "app-1", bot, false))),
		alertThing("g-bot-then-colleague", assistant.KindMention, "100", says(msg("m1", "app-1", bot, true), msg("m2", "sender-a", colleague, false))),
		alertThing("g-outside", assistant.KindMention, "100", says(msg("m1", "sender-x", outside, true))),
		alertThing("g-not-known", assistant.KindMention, "100", says(msg("m1", "sender-y", "", true))),
		// Only an at-all: the connector does not call that a mention of the owner.
		alertThing("g-at-all", assistant.KindMention, "100", says(msg("m1", "sender-a", colleague, false))),
		alertThing("g-old-connector", assistant.KindMention, "100", nil),
		alertThing("g-recalled", assistant.KindMention, "100", says(msg("m1", "sender-a", colleague, true))),
	)
	want("100", map[string]string{
		"dm-colleague":         inboxcontext.NeedsYouAlertDM,
		"dm-old-connector":     inboxcontext.NeedsYouAlertSenderUnknown,
		"dm-same-org-bot":      inboxcontext.NeedsYouAlertBot,
		"dm-newest-not-known":  inboxcontext.NeedsYouAlertSenderUnknown,
		"dm-newest-bot":        inboxcontext.NeedsYouAlertBot,
		"g-colleague-then-bot": inboxcontext.NeedsYouAlertMention,
		"g-bot-then-colleague": inboxcontext.NeedsYouAlertMentionerBot,
		"g-outside":            inboxcontext.NeedsYouAlertMentionerExternal,
		"g-not-known":          inboxcontext.NeedsYouAlertMentionerUnknown,
		"g-at-all":             inboxcontext.NeedsYouAlertNoOpenMention,
		"g-old-connector":      inboxcontext.NeedsYouAlertNoMessages,
		"g-recalled":           inboxcontext.NeedsYouAlertMention,
	})

	// The chats move on. The colleague's mention is reported again under the same id (read again, or edited), with an
	// ordinary message after it: it was decided. The other mention was recalled, or edited to mention nobody: its
	// message is no longer among the unanswered ones that mention the owner.
	collectAlertThings(t, svc,
		alertThing("g-colleague-then-bot", assistant.KindMention, "101", says(msg("m1", "sender-a", colleague, true), msg("m2", "app-1", bot, false), msg("m3", "sender-c", colleague, false))),
		alertThing("g-recalled", assistant.KindMention, "101", says(msg("m2", "sender-c", colleague, false))),
	)
	want("101", map[string]string{
		"g-colleague-then-bot": inboxcontext.NeedsYouAlertMentionJudged,
		"g-recalled":           inboxcontext.NeedsYouAlertNoOpenMention,
	})
	if pushes := hub.alerts(); len(pushes) != 0 {
		t.Fatalf("record mode pushed %+v", pushes)
	}
}
