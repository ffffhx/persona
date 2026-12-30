package hub

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A push for a send card that already waited past its reconfirmation moment (the 30-minute reminder) offers no
// Allow button: a tap opens the card, where the owner sees when it was drafted and confirms.
func TestPushOffersNoQuickAllowForStaleSendCard(t *testing.T) {
	past, ahead := time.Now().Add(-time.Minute), time.Now().Add(29*time.Minute)
	card := func(at *time.Time) proto.Interaction {
		return proto.Interaction{ID: "ix_send", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
			SessionID: "s1", CreatedAt: time.Now().Add(-31 * time.Minute), ReconfirmAfter: at}
	}
	category := func(ix proto.Interaction) any {
		return interactionPayload(ix, "server")["aps"].(map[string]any)["category"]
	}
	if got := category(card(&past)); got != "INTERACTION_INPUT" {
		t.Fatalf("stale send card's push category is %v", got)
	}
	if got := category(card(&ahead)); got != "INTERACTION_PERMISSION" {
		t.Fatalf("fresh send card's push category is %v", got)
	}
	if got := category(card(nil)); got != "INTERACTION_PERMISSION" {
		t.Fatalf("ordinary card's push category is %v", got)
	}
}
