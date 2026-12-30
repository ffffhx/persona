package cardpolicy

import (
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The reconfirmation rule of an outward send card. A card that sends something to other people in the owner's name
// is drafted against what the owner knew at that moment; hours later a single tap on it (a pocket touch, a stale
// notification) still sent the old text, and a sent message cannot be taken back. So such a card is valid for
// SendReconfirmWindow after it was drafted: after that an Allow needs the owner's explicit second confirmation
// (Resolution.AckStale), which a client collects only after showing when the card was drafted. The card itself keeps
// its ordinary deadline; Deny, a question and dismissal are never held back.

// SendReconfirmWindow is how long an outward send card accepts a single Allow after it was drafted.
const SendReconfirmWindow = 30 * time.Minute

// ErrSendReconfirmRequired refuses an Allow on an outward send card drafted more than SendReconfirmWindow ago that
// does not carry the owner's second confirmation (HTTP 409, code send_reconfirm_required). The card stays pending.
var ErrSendReconfirmRequired = i18n.Err("assistant-outbound.send_reconfirm_required")

// IsOutwardSendCard reports whether ix is a confirmation card whose Allow sends or writes something to other people
// acting as the owner: the assistant's message_send, an extension's outward write, a connector gate's send (all
// carry the manager-owned OutwardWrite mark). An owner-action proposal is not one: it is answered by an exact phrase
// against its own durable book and states its own lifetime.
func IsOutwardSendCard(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission && ix.OutwardWrite && !ix.OwnerProposal && ix.ApprovalBatchID == ""
}

// SendReconfirmAfter is the moment from which ix needs a second confirmation to be allowed; ok is false for a card
// the rule does not apply to (not an outward send card, or one with no creation time to measure from).
func SendReconfirmAfter(ix proto.Interaction) (at time.Time, ok bool) {
	if !IsOutwardSendCard(ix) || ix.CreatedAt.IsZero() {
		return time.Time{}, false
	}
	return ix.CreatedAt.Add(SendReconfirmWindow).UTC(), true
}

// SendNeedsReconfirm reports whether ix is an outward send card drafted at least SendReconfirmWindow before now.
func SendNeedsReconfirm(ix proto.Interaction, now time.Time) bool {
	at, ok := SendReconfirmAfter(ix)
	return ok && !now.Before(at)
}

// StampSendReconfirm sets the card's displayed ReconfirmAfter from its creation time, and clears whatever an
// untrusted source declared on any other card. Clients read the field to show the drafted time and to ask for the
// second confirmation; the server never trusts it back and measures from CreatedAt (ValidateSendReconfirm).
func StampSendReconfirm(ix proto.Interaction) proto.Interaction {
	at, ok := SendReconfirmAfter(ix)
	if !ok {
		ix.ReconfirmAfter = time.Time{}
		return ix
	}
	ix.ReconfirmAfter = at
	return ix
}

// ValidateSendReconfirm refuses r when it allows an outward send card drafted at least SendReconfirmWindow before
// now without the owner's second confirmation. Every other answer passes: Deny, dismissal and cancellation send
// nothing. It is checked when the answer is claimed, never again while the approved send is applied, so an answer
// accepted just inside the window is not refused for the time its own execution took.
func ValidateSendReconfirm(ix proto.Interaction, r proto.Resolution, now time.Time) error {
	if r.Dismiss || r.Cancel || r.Allow == nil || !*r.Allow {
		return nil
	}
	if r.AckStale || !SendNeedsReconfirm(ix, now) {
		return nil
	}
	return ErrSendReconfirmRequired
}
