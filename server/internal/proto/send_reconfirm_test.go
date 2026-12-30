package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A card needs its second confirmation only from the moment the manager stamped on it; a card without the stamp
// never does.
func TestInteractionNeedsSendReconfirm(t *testing.T) {
	at := time.Date(2026, 12, 29, 7, 30, 0, 0, time.UTC)
	ix := Interaction{Kind: IxPermission, OutwardWrite: true, ReconfirmAfter: at}
	if ix.NeedsSendReconfirm(at.Add(-time.Second)) {
		t.Fatal("needs reconfirmation before its moment")
	}
	if !ix.NeedsSendReconfirm(at) || !ix.NeedsSendReconfirm(at.Add(6*time.Hour)) {
		t.Fatal("does not need reconfirmation from its moment on")
	}
	if (Interaction{Kind: IxPermission, OutwardWrite: true}).NeedsSendReconfirm(at.Add(48 * time.Hour)) {
		t.Fatal("a card without reconfirm_after needs reconfirmation")
	}
}

// A notification offers no Allow button for a secret handoff or for a send card that waited past its moment (its
// 30-minute reminder): a tap opens the card. A send card still inside its window keeps the button.
func TestInteractionApprovedOnCardOnly(t *testing.T) {
	at := time.Date(2026, 12, 29, 7, 30, 0, 0, time.UTC)
	send := Interaction{Kind: IxPermission, ToolName: "message_send", OutwardWrite: true, ReconfirmAfter: at}
	if send.ApprovedOnCardOnly(at.Add(-time.Minute)) {
		t.Fatal("a send card inside its window lost its notification Allow")
	}
	if !send.ApprovedOnCardOnly(at) || !send.ApprovedOnCardOnly(at.Add(6*time.Hour)) {
		t.Fatal("a send card that waited keeps a notification Allow")
	}
	if !(Interaction{Kind: IxPermission, ToolName: SecretHandoffTool}).ApprovedOnCardOnly(at) {
		t.Fatal("a secret handoff keeps a notification Allow")
	}
	if (Interaction{Kind: IxPermission, ToolName: "Bash"}).ApprovedOnCardOnly(at.Add(48 * time.Hour)) {
		t.Fatal("an ordinary permission card lost its notification Allow")
	}
}

func TestSendReconfirmWireFields(t *testing.T) {
	yes := true
	raw, err := json.Marshal(Resolution{Allow: &yes})
	if err != nil || strings.Contains(string(raw), "ack_stale") {
		t.Fatalf("a plain Allow carries ack_stale: %s, %v", raw, err)
	}
	var r Resolution
	if err := json.Unmarshal([]byte(`{"allow":true,"ack_stale":true}`), &r); err != nil || !r.AckStale || !r.UserAllowed() {
		t.Fatalf("ack_stale not read: %+v, %v", r, err)
	}
	var ix Interaction
	if err := json.Unmarshal([]byte(`{"id":"ix_1","kind":"permission","reconfirm_after":"2026-12-29T07:30:00Z"}`), &ix); err != nil ||
		!ix.ReconfirmAfter.Equal(time.Date(2026, 12, 29, 7, 30, 0, 0, time.UTC)) {
		t.Fatalf("reconfirm_after not read: %v, %v", ix.ReconfirmAfter, err)
	}
	if raw, err := json.Marshal(Interaction{ID: "ix_2", Kind: IxPermission}); err != nil || strings.Contains(string(raw), "reconfirm_after") {
		t.Fatalf("a card that is not a send card carries reconfirm_after: %s, %v", raw, err)
	}
}
