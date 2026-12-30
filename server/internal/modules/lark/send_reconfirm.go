package lark

import (
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The second confirmation of an outward send card in the bot chat. A Feishu card button cannot open a dialog that
// knows how long the card has waited, so a card past its reconfirmation moment (proto.Interaction.NeedsSendReconfirm)
// is confirmed by pressing Allow twice: the first press sends nothing and answers with a toast saying how long ago
// the card was drafted, and a second press inside sendReconfirmPressWindow is the owner's second confirmation
// (Resolution.AckStale). A press that follows the first within sendReconfirmPressGap is the same touch landing twice
// and confirms nothing.
const (
	sendReconfirmPressWindow = 2 * time.Minute
	sendReconfirmPressGap    = 2 * time.Second
)

// confirmStaleSendPress records an Allow press on the stale send card id (the occurrence created at createdAt) and
// reports whether it is the confirming second press. The first press arms the card and reports false; so does a
// press too soon after it, or one after the window ended, which arms it again.
func (s core) confirmStaleSendPress(id string, createdAt, now time.Time) bool {
	b := s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, at := range b.sendReconfirm {
		if now.Sub(at) > sendReconfirmPressWindow {
			delete(b.sendReconfirm, k)
		}
	}
	key := id + "@" + createdAt.UTC().Format(time.RFC3339Nano)
	first, armed := b.sendReconfirm[key]
	switch {
	case !armed:
		if b.sendReconfirm == nil {
			b.sendReconfirm = map[string]time.Time{}
		}
		b.sendReconfirm[key] = now
		return false
	case now.Sub(first) < sendReconfirmPressGap:
		return false
	}
	delete(b.sendReconfirm, key)
	return true
}

// staleSendToast tells the owner how long ago the send card was drafted and that a second Allow sends it.
func staleSendToast(l i18n.Lang, ix proto.Interaction, now time.Time) string {
	age := now.Sub(ix.CreatedAt)
	if ix.CreatedAt.IsZero() || age < 0 {
		age = 0
	}
	if age < 2*time.Hour {
		return i18n.T(l, "assistant-feishu_cards.send_reconfirm_minutes", i18n.Args{"count": max(1, int(age/time.Minute))})
	}
	return i18n.T(l, "assistant-feishu_cards.send_reconfirm_hours", i18n.Args{"count": int(age / time.Hour)})
}
