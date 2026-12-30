package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// One Allow never confirms; a second one inside the window does; two that land together are one touch.
func TestSendReconfirmPressesNeedTwoSeparateAllows(t *testing.T) {
	var b sendReconfirmPresses
	t0 := time.Date(2026, 12, 29, 13, 15, 0, 0, time.UTC)
	if b.confirm("ix_a", t0) {
		t.Fatal("the first Allow confirmed")
	}
	if b.confirm("ix_a", t0.Add(300*time.Millisecond)) {
		t.Fatal("a double touch confirmed")
	}
	if b.confirm("ix_b", t0.Add(5*time.Second)) {
		t.Fatal("another card's first Allow confirmed")
	}
	if !b.confirm("ix_a", t0.Add(5*time.Second)) {
		t.Fatal("the second Allow did not confirm")
	}
	// The same answer is checked again on its way to the card: the confirmation carries for a moment.
	if !b.confirm("ix_a", t0.Add(6*time.Second)) {
		t.Fatal("the confirmation did not carry to the card's own check")
	}
	// Later it is spent: the next Allow starts over.
	if b.confirm("ix_a", t0.Add(5*time.Second+sendReconfirmCarry+time.Second)) {
		t.Fatal("a spent confirmation was reused")
	}
}

func TestSendReconfirmPressesForgetAnOldFirstAllow(t *testing.T) {
	var b sendReconfirmPresses
	t0 := time.Date(2026, 12, 29, 13, 15, 0, 0, time.UTC)
	b.confirm("ix_a", t0)
	late := t0.Add(sendReconfirmPressWindow + time.Second)
	if b.confirm("ix_a", late) {
		t.Fatal("an Allow after the window confirmed")
	}
	if !b.confirm("ix_a", late.Add(3*time.Second)) {
		t.Fatal("the Allow after the window did not start a new confirmation")
	}
	b.confirm("ix_old", t0)
	b.confirm("ix_new", t0.Add(sendReconfirmPressWindow+sendReconfirmCarry+time.Minute))
	b.mu.Lock()
	_, kept := b.m["ix_old"]
	b.mu.Unlock()
	if kept {
		t.Fatal("an abandoned first Allow was kept")
	}
}

// Only the owner's own second Allow confirms; an answer given for them, a Deny, or any answer to a fresh or ordinary
// card comes back as it was.
func TestConfirmedSendAnswer(t *testing.T) {
	yes, no := true, false
	stale := proto.Interaction{ID: "ix_send", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true, CreatedAt: time.Now().Add(-6 * time.Hour)}
	fresh := stale
	fresh.ID, fresh.CreatedAt = "ix_fresh", time.Now().Add(-time.Minute)
	plain := proto.Interaction{ID: "ix_plain", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: stale.CreatedAt}

	s := &Service{}
	if r := s.confirmedSendAnswer(stale, proto.Resolution{Allow: &yes}, false); r.AckStale {
		t.Fatal("the first Allow of a stale send card was confirmed")
	}
	// Answers given for the owner never confirm, however many arrive.
	s.sendReconfirm.m[stale.ID+"@"+stale.CreatedAt.UTC().Format(time.RFC3339Nano)] = sendReconfirmPress{first: time.Now().Add(-10 * time.Second)}
	for name, r := range map[string]proto.Resolution{
		"assistant":  {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant},
		"remembered": {Allow: &yes, Remembered: true},
		"deny":       {Allow: &no},
	} {
		if got := s.confirmedSendAnswer(stale, r, false); got.AckStale {
			t.Fatalf("%s answer was confirmed", name)
		}
	}
	if got := s.confirmedSendAnswer(stale, proto.Resolution{Allow: &yes}, true); got.AckStale {
		t.Fatal("a standing authorization was confirmed")
	}
	if got := s.confirmedSendAnswer(stale, proto.Resolution{Allow: &yes}, false); !got.AckStale {
		t.Fatal("the owner's second Allow was not confirmed")
	}
	for _, ix := range []proto.Interaction{fresh, plain} {
		if got := s.confirmedSendAnswer(ix, proto.Resolution{Allow: &yes}, false); got.AckStale {
			t.Fatalf("%s: an Allow that needs no confirmation was marked", ix.ID)
		}
	}
	s.sendReconfirm.mu.Lock()
	n := len(s.sendReconfirm.m)
	s.sendReconfirm.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d cards remembered, want only the stale send card", n)
	}
}
