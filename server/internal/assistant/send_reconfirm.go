package assistant

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// The second confirmation of an outward send card for an answer that cannot carry it. A current app shows when the
// card was drafted, asks, and sends ack_stale with its Allow. An older app, a notification's Allow button, the watch
// or a chat channel sends a bare Allow, and must not be locked out of a card that only waited too long. For those the
// owner confirms by answering twice: the first Allow on a card past its reconfirmation moment is refused with
// cardpolicy.ErrSendReconfirmRequired, which says so, and a second Allow of the same card inside
// sendReconfirmPressWindow is the confirmation. Two answers closer than sendReconfirmPressGap are one touch landing
// twice and confirm nothing. So a single tap never sends a card that waited, on any client.
const (
	sendReconfirmPressWindow = 2 * time.Minute
	sendReconfirmPressGap    = 2 * time.Second
	// sendReconfirmCarry is how long a confirmation still counts after it was given: one answer is checked at more
	// than one point on its way (the channel's entry, then the card's own resolve).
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

// confirmedSendAnswer returns r with AckStale set when r is the owner's own Allow of the outward send card ix, the
// card waited past its reconfirmation moment, and this Allow is the confirming second one. Every other answer comes
// back unchanged, so cardpolicy.ValidateSendReconfirm refuses a first Allow and passes the rest. Only the owner's own
// answer counts: one given for them (an assistant, a remembered Always, a standing authorization) is nobody looking
// at the card again.
func (s *Service) confirmedSendAnswer(ix proto.Interaction, r proto.Resolution, authorized bool) proto.Resolution {
	now := time.Now()
	if cardpolicy.ValidateSendReconfirm(ix, r, now) == nil || authorized || r.AnsweredBy != "" || r.Remembered {
		return r
	}
	if s.sendReconfirm.confirm(ix.ID+"@"+ix.CreatedAt.UTC().Format(time.RFC3339Nano), now) {
		r.AckStale = true
	}
	return r
}
