package approvaldurable

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/proto"
)

// The second confirmation of an outward send card for an answer that cannot carry it. A current app shows when the
// card was drafted, asks, and sends ack_stale with its Allow. An older app, a notification's Allow button, the watch
// or a chat channel sends a bare Allow, and must not be locked out of a card that only waited too long. For those the
// owner confirms by answering twice: the first Allow on a card past its reconfirmation moment is refused with
// cardpolicy.ErrSendReconfirmRequired, whose text says so, and a second Allow of the same card inside
// sendReconfirmPressWindow is the confirmation. Two answers closer than sendReconfirmPressGap are one touch landing
// twice and confirm nothing. So a single touch never sends a card that waited, on any client.
const (
	sendReconfirmPressWindow = 2 * time.Minute
	sendReconfirmPressGap    = 2 * time.Second
	// sendReconfirmCarry is how long a confirmation still counts after it was given: one answer is checked at more
	// than one point on its way (a channel's entry, then the card's own resolve).
	sendReconfirmCarry = 15 * time.Second
)

// sendReconfirmPresses remembers, per card occurrence, the first refused Allow and the confirming one. In memory
// only: after a restart the first Allow is asked for again.
type sendReconfirmPresses struct {
	mu sync.Mutex
	m  map[string]sendReconfirmPress
}

type sendReconfirmPress struct {
	first     time.Time
	confirmed time.Time
}

// sendReconfirms is the manager's one book of those presses: a card is answered through routes that share no
// component (the apps' resolve, a channel's owner action, an in-memory tool card), and all of them meet here.
var sendReconfirms sendReconfirmPresses

// confirm records an Allow on the card key at now and reports whether it confirms the send.
func (b *sendReconfirmPresses) confirm(key string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, p := range b.m {
		if now.Sub(p.first) > sendReconfirmPressWindow+sendReconfirmCarry {
			delete(b.m, k)
		}
	}
	p, armed := b.m[key]
	switch {
	case armed && !p.confirmed.IsZero() && now.Sub(p.confirmed) <= sendReconfirmCarry:
		return true
	case !armed || !p.confirmed.IsZero() || now.Sub(p.first) > sendReconfirmPressWindow:
		if b.m == nil {
			b.m = map[string]sendReconfirmPress{}
		}
		b.m[key] = sendReconfirmPress{first: now}
		return false
	case now.Sub(p.first) < sendReconfirmPressGap:
		return false
	}
	p.confirmed = now
	b.m[key] = p
	return true
}

// validateSendReconfirm refuses an Allow of the outward send card ix that waited past its reconfirmation moment,
// unless r carries the owner's second confirmation or is the owner's own confirming second Allow (book). An answer
// given for the owner (an assistant, a remembered Always) is nobody looking at the card again: it never confirms.
func validateSendReconfirm(book *sendReconfirmPresses, ix proto.Interaction, r proto.Resolution, now time.Time) error {
	err := cardpolicy.ValidateSendReconfirm(ix, r, now)
	if err == nil || r.AnsweredBy != "" || r.Remembered {
		return err
	}
	if book.confirm(ix.ID+"@"+ix.CreatedAt.UTC().Format(time.RFC3339Nano), now) {
		return nil
	}
	return err
}

// ValidateOwnerAnswer is what an answer must pass before its card, or a channel's one-time owner action, is claimed:
// the sender whitelist (ValidateSenderSelection) and, on an outward send card that waited, the owner's second
// confirmation. A refusal leaves the card pending. It is not called again while an approved send is applied, so an
// answer accepted just inside the window is not refused for the time its own execution took.
func ValidateOwnerAnswer(ix proto.Interaction, r proto.Resolution) error {
	if err := ValidateSenderSelection(ix, r); err != nil {
		return err
	}
	return validateSendReconfirm(&sendReconfirms, ix, r, time.Now())
}

// AnswerRefusalCode is the HTTP error code of an outbound card's refused answer, "" for any other error. Each of
// these leaves the card pending for the owner to answer again.
func AnswerRefusalCode(err error) string {
	switch {
	case errors.Is(err, outboundvoice.ErrApprovedTextMismatch):
		return "approved_text_mismatch"
	case errors.Is(err, outboundvoice.ErrAckRequired):
		return "voice_lint_ack_required"
	case errors.Is(err, outboundvoice.ErrInvalidEditReason):
		return "invalid_edit_reason"
	case errors.Is(err, cardpolicy.ErrSendReconfirmRequired):
		return proto.CodeSendReconfirmRequired
	}
	return ""
}

// AnswerRefusalStatus is the HTTP status that goes with AnswerRefusalCode: 409 when the card and the answer disagree
// (the text changed, the card waited), 400 when the answer itself is incomplete.
func AnswerRefusalStatus(err error) int {
	if errors.Is(err, outboundvoice.ErrApprovedTextMismatch) || errors.Is(err, cardpolicy.ErrSendReconfirmRequired) {
		return http.StatusConflict
	}
	return http.StatusBadRequest
}
