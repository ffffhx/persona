package record

import (
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ChainStep is what the chain rules of inboxcontext read of an entry.
func ChainStep(e InboxChainEntry) inboxcontext.ChainStep {
	return inboxcontext.ChainStepOf(e.Kind, e.At).Batch(e.Sender, e.Count, e.Messages)
}

// NameNewerMessages adds to body, a refused send's answer, the messages that came into the item since its current
// reply suggestion was drafted, where its chain can tell which (inboxcontext.NameNewerMessages). handling is the
// kind of the chain entry a draft leaves. An item with no current suggestion adds nothing.
func (it *InboxItem) NameNewerMessages(l i18n.Lang, body map[string]any, handling string) {
	if g := CurrentSuggestion(it); g != nil {
		inboxcontext.NameNewerMessages(l, body, it.Chain, g.At, ChainStep, ChainReceived, handling)
	}
}
