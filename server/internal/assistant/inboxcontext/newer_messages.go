package inboxcontext

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ChainStep is what the rules of this package read of one entry of an item's handling chain. The inbox keeps the
// entry itself and hands this view over (its kind, time, sender, count and the messages a received batch holds).
// Its fields are private (the domain rules' app-exported-record): ChainStepOf starts one with what every entry has,
// and Batch adds what a received batch holds, so the kind and the sender are never side by side in a call.
type ChainStep struct {
	kind     string
	at       time.Time
	sender   string
	count    int
	messages []assistantwire.InboxChainMessage
}

// ChainStepOf is the entry of kind made at at.
func ChainStepOf(kind string, at time.Time) ChainStep { return ChainStep{kind: kind, at: at} }

// Batch adds what a received entry holds: who sent the batch, how many messages it counts and the ones it keeps.
func (s ChainStep) Batch(sender string, count int, messages []assistantwire.InboxChainMessage) ChainStep {
	s.sender, s.count, s.messages = sender, count, messages
	return s
}

// NewerMessagesMax is how many of the messages that came in after a draft a refusal names, the newest.
const NewerMessagesMax = 10

// NameNewerMessages completes the body of a send refused because the conversation moved on (reply_target_changed)
// with which message it was: "newer_messages" lists what came in since the reply suggestion drafted at draftAt
// (NewerMessages), and "error" becomes the sentence that quotes the latest one when it has words. The other side's
// own words are inserted as written: their punctuation stays (i18n.Verbatim). The body is left as it is when the
// chain cannot tell which messages are newer (ReceivedAfterDraft): the refusal then says only that there are some.
func NameNewerMessages[E any](l i18n.Lang, body map[string]any, chain []E, draftAt time.Time, stepOf func(E) ChainStep, received, handling string) {
	after := ReceivedAfterDraft(chain, draftAt, func(e E) string { return stepOf(e).kind }, func(e E) time.Time { return stepOf(e).at }, received, handling)
	newer, latest := NewerMessages(MapSlice(after, stepOf))
	if len(newer) == 0 {
		return
	}
	body["newer_messages"] = newer
	if latest != "" {
		body["error"] = i18n.T(l, "assistant-inbox.reply_target_changed_latest", i18n.Args{"latest": i18n.Verbatim(latest)})
	}
}

// NewerMessages lists what the received batches hold, oldest first: who wrote, the text as the chain keeps it
// (clipped there) and when; a batch the chain holds no messages of is one row with its count. Only the newest
// NewerMessagesMax rows are kept. latest is the newest message in words ("sender: text"), "" when it has no text.
func NewerMessages(batches []ChainStep) (newer []map[string]any, latest string) {
	for _, e := range batches {
		if len(e.messages) == 0 {
			newer, latest = append(newer, map[string]any{"sender": e.sender, "count": max(e.count, 1), "at": e.at.UTC()}), ""
			continue
		}
		for _, m := range e.messages {
			at, sender := e.at, cmp.Or(m.Sender, e.sender)
			if m.At != nil {
				at = *m.At
			}
			newer = append(newer, map[string]any{"sender": sender, "text": m.Text, "at": at.UTC()})
			if latest = m.Text; sender != "" && latest != "" {
				latest = sender + ": " + latest
			}
		}
	}
	return TailSlice(newer, NewerMessagesMax), latest
}

// ReceivedAfterDraft returns the chain's received entries that came in after the reply suggestion drafted at draftAt
// was published: what the owner has not seen answered when a send is refused because the conversation moved on.
//
// The chain is the evidence. Publishing a reply suggestion adds a handling entry stamped with the suggestion's own
// time, and a batch of messages that comes in afterwards starts a received entry of its own (a batch merges only
// into a received entry right before it), so the received entries after that handling entry are the newer messages.
// Times are not compared beyond finding that entry: a received entry's time is the source's, which may be older
// than the draft for a message collected after it.
//
// It returns nothing rather than guess when the chain cannot tell: no draft time, or no handling entry with it (a
// suggestion from before chains, or one whose entry the chain's limit already dropped). A message collected while
// the draft was being written sits before the entry and counts as answered.
func ReceivedAfterDraft[E any](chain []E, draftAt time.Time, kindOf func(E) string, atOf func(E) time.Time, received, handling string) []E {
	if draftAt.IsZero() {
		return nil
	}
	anchor := -1
	for i := len(chain) - 1; i >= 0; i-- {
		if kindOf(chain[i]) == handling && atOf(chain[i]).Equal(draftAt) {
			anchor = i
			break
		}
	}
	if anchor < 0 {
		return nil
	}
	var out []E
	for _, e := range chain[anchor+1:] {
		if kindOf(e) == received {
			out = append(out, e)
		}
	}
	return out
}
