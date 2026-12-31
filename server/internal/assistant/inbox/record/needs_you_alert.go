package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// What a needs-you alert pass reads of an item (inboxcontext.RunNeedsYouAlerts). The rules, the marker and the
// decisions it keeps are inboxcontext's; here is only the item's own shape handed to them.

// ChainTail is the index of the chain's newest entry that is not an alert decision (inboxcontext.ChainTail): what the
// inbox reads as the chain's last entry. -1 for an empty chain.
func ChainTail(chain []InboxChainEntry) int { return inboxcontext.ChainTail(chain, ChainStep) }

// needsYouAlertEntry is a needs-you alert decision as an item's listing shows it among its chain's entries.
func needsYouAlertEntry(id string, at time.Time, text, detail string) InboxChainEntry {
	return InboxChainEntry{ID: id, Kind: inboxcontext.NeedsYouAlertChain, At: at, Text: text, Detail: detail, Via: ViaAssistant}
}

// NeedsYouAlertView is what a needs-you alert pass reads of the item. With the items' lock held.
func (it *InboxItem) NeedsYouAlertView() inboxcontext.NeedsYouAlertItem {
	return inboxcontext.NeedsYouAlertOf(it.ID, &it.NeedsYouAlert).Blocks(it.Lark, it.Group, it.Connector).
		Newest(it.Last).From(it.Source).ReadBy(it.Account).OfKind(it.Kind).HasMail(it.Mail != nil).HasOtherBlock(it.Doc != nil || it.Moment != nil).
		InNeedsYou(it.Section() == TierAction && (it.Tiered() || it.Suggestion != nil || it.Handling != nil)).
		Open(it.Open()).ConversationTakes(it.HandlesNewMessages()).
		Read(it.Read).Excluded(it.VisibilityExcluded).AutoAgent(it.Agent != nil && it.Agent.AutoAgentNotify != nil).
		Answered(it.OwnerResponse).SenderExternal(it.SenderExternal).Messages(it.AlertMessages).Arrived(it.ArrivedAt).Updated(it.UpdatedAt).
		Titled(it.Title).SentBy(it.Sender).Previewed(it.Preview).Summarized(it.Summary)
}

// OwnerActedSince says whether the item's chain holds a step of the owner's from since on: a reply, here or in the
// source, a decision on a suggestion, the item filed or reopened. With the items' lock held.
func (it *InboxItem) OwnerActedSince(since time.Time) bool {
	return inboxcontext.ChainStepSince(it.Chain, since, ChainStep,
		ChainSent, ChainSelfReplied, ChainConfirmed, ChainRejected, ChainInstructed, ChainDone, ChainReopened)
}
