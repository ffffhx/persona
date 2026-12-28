package inboxcontext

import "time"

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
